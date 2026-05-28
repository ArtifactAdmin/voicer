package server

import (
	"sort"
	"sync"
	"time"
)

type room struct {
	manager      *roomManager
	name         string
	mu           sync.RWMutex
	participants map[string]*participant
	publications map[string]*publishedTrack
}

func (r *room) addParticipant(p *participant) {
	r.mu.Lock()
	r.participants[p.id] = p
	snapshots := r.participantSnapshotsLocked()
	r.mu.Unlock()

	r.broadcastParticipants(snapshots)
}

func (r *room) removeParticipant(p *participant) {
	r.mu.Lock()
	delete(r.participants, p.id)
	snapshots := r.participantSnapshotsLocked()
	empty := len(r.participants) == 0
	r.mu.Unlock()

	r.broadcastParticipants(snapshots)
	if empty {
		r.manager.removeIfEmpty(r)
	}
}

func (r *room) addPublication(pub *publishedTrack) {
	r.mu.Lock()
	r.publications[pub.id] = pub
	targets := r.readyParticipantsLockedExcept(pub.owner.id)
	r.mu.Unlock()

	for _, target := range targets {
		target.addSubscriptions([]*publishedTrack{pub})
	}
}

func (r *room) removePublication(pub *publishedTrack) {
	r.mu.Lock()
	if _, ok := r.publications[pub.id]; !ok {
		r.mu.Unlock()
		return
	}

	delete(r.publications, pub.id)
	targets := r.participantsLocked()
	r.mu.Unlock()

	for _, target := range targets {
		if target.id == pub.owner.id {
			continue
		}

		target.removeSubscription(pub.id)
	}
}

func (r *room) attachExistingTracks(target *participant) {
	r.mu.RLock()
	publications := make([]*publishedTrack, 0, len(r.publications))
	for _, pub := range r.publications {
		if pub.owner.id == target.id {
			continue
		}
		publications = append(publications, pub)
	}
	r.mu.RUnlock()

	target.addSubscriptions(publications)
}

func (r *room) isEmpty() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.participants) == 0
}

func (r *room) broadcastParticipants(snapshots []participantSnapshot) {
	r.mu.RLock()
	targets := make([]*participant, 0, len(r.participants))
	for _, participant := range r.participants {
		targets = append(targets, participant)
	}
	r.mu.RUnlock()

	msg := signalMessage{
		Type:         "participants",
		Participants: snapshots,
	}
	for _, participant := range targets {
		if err := participant.send(msg); err != nil {
			participant.server.logger.Printf("broadcast participants: %v", err)
			participant.close()
		}
	}
}

func (r *room) broadcastChat(sender *participant, message string) {
	r.mu.RLock()
	targets := make([]*participant, 0, len(r.participants))
	for _, participant := range r.participants {
		targets = append(targets, participant)
	}
	r.mu.RUnlock()

	payload := signalMessage{
		Type:          "chat",
		ParticipantID: sender.id,
		Name:          sender.name,
		Message:       message,
		SentAt:        time.Now().UTC().Format(time.RFC3339),
	}

	for _, participant := range targets {
		if err := participant.send(payload); err != nil {
			participant.server.logger.Printf("broadcast chat: %v", err)
			participant.close()
		}
	}
}

func (r *room) participantSnapshotsLocked() []participantSnapshot {
	snapshots := make([]participantSnapshot, 0, len(r.participants))
	for _, participant := range r.participants {
		snapshots = append(snapshots, participantSnapshot{
			ID:   participant.id,
			Name: participant.name,
		})
	}

	sort.Slice(snapshots, func(i, j int) bool {
		if snapshots[i].Name == snapshots[j].Name {
			return snapshots[i].ID < snapshots[j].ID
		}
		return snapshots[i].Name < snapshots[j].Name
	})

	return snapshots
}

func (r *room) readyParticipantsLockedExcept(excludedID string) []*participant {
	targets := make([]*participant, 0, len(r.participants))
	for _, participant := range r.participants {
		if participant.id == excludedID || !participant.isReady() {
			continue
		}

		targets = append(targets, participant)
	}

	return targets
}

func (r *room) participantsLocked() []*participant {
	targets := make([]*participant, 0, len(r.participants))
	for _, participant := range r.participants {
		targets = append(targets, participant)
	}

	return targets
}
