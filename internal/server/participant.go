package server

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

var errParticipantClosed = errors.New("participant closed")

type participant struct {
	server *Server
	room   *room
	conn   *websocket.Conn
	pc     *webrtc.PeerConnection

	id   string
	name string

	wsMu sync.Mutex

	mu               sync.Mutex
	closed           bool
	ready            bool
	publications     map[string]*publishedTrack
	subscriptions    map[string]*subscription
	initialOfferSeen bool

	negotiationMu  sync.Mutex
	negotiating    bool
	negotiateAgain bool
	awaitingAnswer chan struct{}
	done           chan struct{}
}

type publishedTrack struct {
	id       string
	owner    *participant
	codec    webrtc.RTPCodecCapability
	streamID string

	mu          sync.RWMutex
	subscribers map[string]*subscription
	closed      bool
	closeOnce   sync.Once
}

type subscription struct {
	publication *publishedTrack
	track       *webrtc.TrackLocalStaticRTP
	sender      *webrtc.RTPSender
}

func newParticipant(server *Server, room *room, conn *websocket.Conn, name string) (*participant, error) {
	pc, err := server.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, fmt.Errorf("new peer connection: %w", err)
	}

	p := &participant{
		server:        server,
		room:          room,
		conn:          conn,
		pc:            pc,
		id:            randomID(),
		name:          name,
		publications:  make(map[string]*publishedTrack),
		subscriptions: make(map[string]*subscription),
		done:          make(chan struct{}),
	}

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			p.close()
		}
	})

	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if track.Kind() != webrtc.RTPCodecTypeAudio {
			return
		}

		pub := &publishedTrack{
			id:          p.id + ":" + track.ID(),
			owner:       p,
			codec:       track.Codec().RTPCodecCapability,
			streamID:    "participant-" + p.id,
			subscribers: make(map[string]*subscription),
		}

		if !p.addPublication(pub) {
			return
		}

		p.room.addPublication(pub)
		go pub.forwardRTP(track)
	})

	return p, nil
}

func (p *participant) handleRemoteOffer(sdp string) error {
	p.mu.Lock()
	if p.initialOfferSeen {
		p.mu.Unlock()
		return errors.New("initial offer already handled")
	}
	p.initialOfferSeen = true
	p.mu.Unlock()

	if err := p.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  sdp,
	}); err != nil {
		return fmt.Errorf("set remote description: %w", err)
	}

	answer, err := p.pc.CreateAnswer(nil)
	if err != nil {
		return fmt.Errorf("create answer: %w", err)
	}

	gatherComplete := webrtc.GatheringCompletePromise(p.pc)
	if err := p.pc.SetLocalDescription(answer); err != nil {
		return fmt.Errorf("set local description: %w", err)
	}
	<-gatherComplete

	if err := p.send(signalMessage{
		Type: "answer",
		SDP:  p.pc.LocalDescription().SDP,
	}); err != nil {
		return fmt.Errorf("send answer: %w", err)
	}

	firstReady := p.markReady()
	if firstReady {
		p.room.attachExistingTracks(p)
	}

	return nil
}

func (p *participant) handleRemoteAnswer(sdp string) error {
	if err := p.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  sdp,
	}); err != nil {
		return fmt.Errorf("set remote answer: %w", err)
	}

	p.negotiationMu.Lock()
	answerSignal := p.awaitingAnswer
	p.awaitingAnswer = nil
	p.negotiationMu.Unlock()

	if answerSignal != nil {
		close(answerSignal)
	}

	return nil
}

func (p *participant) send(msg signalMessage) error {
	p.wsMu.Lock()
	defer p.wsMu.Unlock()
	return p.conn.WriteJSON(msg)
}

func (p *participant) isReady() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ready && !p.closed
}

func (p *participant) addPublication(pub *publishedTrack) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return false
	}
	if len(p.publications) >= 1 {
		p.server.logger.Printf("participant %s attempted to publish multiple audio tracks", p.id)
		return false
	}

	p.publications[pub.id] = pub
	return true
}

func (p *participant) addSubscriptions(publications []*publishedTrack) {
	added := 0
	for _, pub := range publications {
		if pub == nil || pub.owner.id == p.id {
			continue
		}

		if err := p.addSubscription(pub); err != nil {
			if !errors.Is(err, errParticipantClosed) {
				p.server.logger.Printf("add subscription: %v", err)
			}
			return
		}
		added++
	}

	if added > 0 {
		p.queueNegotiation()
	}
}

func (p *participant) addSubscription(pub *publishedTrack) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errParticipantClosed
	}
	if !p.ready {
		p.mu.Unlock()
		return nil
	}
	if _, exists := p.subscriptions[pub.id]; exists {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()

	relayTrack, err := webrtc.NewTrackLocalStaticRTP(
		pub.codec,
		"audio-"+pub.owner.id,
		pub.streamID,
	)
	if err != nil {
		return fmt.Errorf("new relay track: %w", err)
	}

	sender, err := p.pc.AddTrack(relayTrack)
	if err != nil {
		return fmt.Errorf("add relay track: %w", err)
	}

	sub := &subscription{
		publication: pub,
		track:       relayTrack,
		sender:      sender,
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errParticipantClosed
	}
	p.subscriptions[pub.id] = sub
	p.mu.Unlock()

	pub.addSubscriber(p.id, sub)
	go p.drainRTCP(sender)
	return nil
}

func (p *participant) removeSubscription(publicationID string) {
	p.mu.Lock()
	sub, ok := p.subscriptions[publicationID]
	if ok {
		delete(p.subscriptions, publicationID)
	}
	closed := p.closed
	p.mu.Unlock()

	if !ok {
		return
	}

	sub.publication.removeSubscriber(p.id)
	if err := p.pc.RemoveTrack(sub.sender); err != nil {
		p.server.logger.Printf("remove track: %v", err)
	}

	if !closed {
		p.queueNegotiation()
	}
}

func (p *participant) markReady() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed || p.ready {
		return false
	}

	p.ready = true
	return true
}

func (p *participant) queueNegotiation() {
	p.mu.Lock()
	ready := p.ready && !p.closed
	p.mu.Unlock()
	if !ready {
		return
	}

	p.negotiationMu.Lock()
	if p.negotiating {
		p.negotiateAgain = true
		p.negotiationMu.Unlock()
		return
	}
	p.negotiating = true
	p.negotiationMu.Unlock()

	go p.negotiationLoop()
}

func (p *participant) negotiationLoop() {
	for {
		if err := p.sendOffer(); err != nil {
			if !errors.Is(err, errParticipantClosed) {
				p.server.logger.Printf("negotiate offer: %v", err)
			}
			p.close()
			return
		}

		p.negotiationMu.Lock()
		if p.negotiateAgain {
			p.negotiateAgain = false
			p.negotiationMu.Unlock()
			continue
		}
		p.negotiating = false
		p.negotiationMu.Unlock()
		return
	}
}

func (p *participant) sendOffer() error {
	offer, err := p.pc.CreateOffer(nil)
	if err != nil {
		return fmt.Errorf("create offer: %w", err)
	}

	gatherComplete := webrtc.GatheringCompletePromise(p.pc)
	if err := p.pc.SetLocalDescription(offer); err != nil {
		return fmt.Errorf("set local offer: %w", err)
	}
	<-gatherComplete

	answerSignal := make(chan struct{})
	p.negotiationMu.Lock()
	p.awaitingAnswer = answerSignal
	p.negotiationMu.Unlock()

	if err := p.send(signalMessage{
		Type: "offer",
		SDP:  p.pc.LocalDescription().SDP,
	}); err != nil {
		return fmt.Errorf("send offer: %w", err)
	}

	select {
	case <-answerSignal:
		return nil
	case <-p.done:
		return errParticipantClosed
	case <-time.After(20 * time.Second):
		return errors.New("timed out waiting for answer")
	}
}

func (p *participant) drainRTCP(sender *webrtc.RTPSender) {
	buf := make([]byte, 1500)
	for {
		if _, _, err := sender.Read(buf); err != nil {
			return
		}
	}
}

func (p *participant) close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true

	publications := make([]*publishedTrack, 0, len(p.publications))
	for _, pub := range p.publications {
		publications = append(publications, pub)
	}
	p.publications = make(map[string]*publishedTrack)

	subscriptions := make([]*subscription, 0, len(p.subscriptions))
	for _, sub := range p.subscriptions {
		subscriptions = append(subscriptions, sub)
	}
	p.subscriptions = make(map[string]*subscription)
	p.mu.Unlock()

	close(p.done)

	p.negotiationMu.Lock()
	answerSignal := p.awaitingAnswer
	p.awaitingAnswer = nil
	p.negotiating = false
	p.negotiateAgain = false
	p.negotiationMu.Unlock()
	if answerSignal != nil {
		close(answerSignal)
	}

	p.room.removeParticipant(p)

	for _, pub := range publications {
		pub.stop()
	}
	for _, sub := range subscriptions {
		sub.publication.removeSubscriber(p.id)
		if err := p.pc.RemoveTrack(sub.sender); err != nil {
			p.server.logger.Printf("remove subscription on close: %v", err)
		}
	}

	_ = p.pc.Close()
	_ = p.conn.Close()
}

func (pub *publishedTrack) addSubscriber(participantID string, sub *subscription) {
	pub.mu.Lock()
	defer pub.mu.Unlock()
	if pub.closed {
		return
	}

	pub.subscribers[participantID] = sub
}

func (pub *publishedTrack) removeSubscriber(participantID string) {
	pub.mu.Lock()
	defer pub.mu.Unlock()
	delete(pub.subscribers, participantID)
}

func (pub *publishedTrack) forwardRTP(track *webrtc.TrackRemote) {
	defer pub.stop()

	for {
		packet, _, err := track.ReadRTP()
		if err != nil {
			return
		}

		pub.mu.RLock()
		subs := make([]*subscription, 0, len(pub.subscribers))
		for _, sub := range pub.subscribers {
			subs = append(subs, sub)
		}
		pub.mu.RUnlock()

		for _, sub := range subs {
			if err := sub.track.WriteRTP(packet); err != nil && !errors.Is(err, webrtc.ErrConnectionClosed) {
				pub.owner.server.logger.Printf("write RTP: %v", err)
			}
		}
	}
}

func (pub *publishedTrack) stop() {
	pub.closeOnce.Do(func() {
		pub.mu.Lock()
		pub.closed = true
		pub.mu.Unlock()
		pub.owner.room.removePublication(pub)
	})
}
