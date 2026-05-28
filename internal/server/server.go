package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/gorilla/websocket"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
)

const (
	defaultRoomName = "lobby"
	maxNameLength   = 32
	maxRoomLength   = 32
	maxChatLength   = 500
)

type Config struct {
	Port     string
	PublicIP string
}

type Server struct {
	api      *webrtc.API
	logger   *log.Logger
	rooms    *roomManager
	static   http.Handler
	upgrader websocket.Upgrader
}

func New(cfg Config, staticFS http.FileSystem) (*Server, error) {
	mediaEngine := &webrtc.MediaEngine{}
	if err := mediaEngine.RegisterDefaultCodecs(); err != nil {
		return nil, fmt.Errorf("register codecs: %w", err)
	}

	interceptors := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(mediaEngine, interceptors); err != nil {
		return nil, fmt.Errorf("register interceptors: %w", err)
	}

	settingEngine := webrtc.SettingEngine{}
	settingEngine.SetIncludeLoopbackCandidate(true)
	if cfg.PublicIP != "" {
		settingEngine.SetNAT1To1IPs([]string{cfg.PublicIP}, webrtc.ICECandidateTypeHost)
	}

	return &Server{
		api:    webrtc.NewAPI(webrtc.WithMediaEngine(mediaEngine), webrtc.WithInterceptorRegistry(interceptors), webrtc.WithSettingEngine(settingEngine)),
		logger: log.Default(),
		rooms:  newRoomManager(),
		static: http.FileServer(staticFS),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin: func(r *http.Request) bool {
				origin := r.Header.Get("Origin")
				if origin == "" {
					return true
				}

				parsed, err := url.Parse(origin)
				return err == nil && strings.EqualFold(parsed.Host, r.Host)
			},
		},
	}, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/ws", http.HandlerFunc(s.handleWebSocket))
	mux.Handle("/", s.static)
	return mux
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Printf("upgrade websocket: %v", err)
		return
	}

	var participant *participant
	defer func() {
		if participant != nil {
			participant.close()
			return
		}

		_ = conn.Close()
	}()

	for {
		var msg signalMessage
		if err := conn.ReadJSON(&msg); err != nil {
			if !websocket.IsCloseError(err, websocket.CloseGoingAway, websocket.CloseNormalClosure) && !errors.Is(err, websocket.ErrCloseSent) {
				s.logger.Printf("read websocket: %v", err)
			}
			return
		}

		switch msg.Type {
		case "join":
			if participant != nil {
				sendError(participant, conn, "already joined")
				continue
			}

			roomName := normalizeRoomName(msg.Room)
			displayName := normalizeParticipantName(msg.Name)

			room := s.rooms.getOrCreate(roomName)
			created, err := newParticipant(s, room, conn, displayName)
			if err != nil {
				sendError(participant, conn, "failed to create participant")
				s.logger.Printf("create participant: %v", err)
				return
			}

			participant = created
			room.addParticipant(participant)
			if err := participant.send(signalMessage{
				Type:          "ready",
				Room:          room.name,
				Name:          participant.name,
				ParticipantID: participant.id,
			}); err != nil {
				s.logger.Printf("send ready: %v", err)
				return
			}

		case "offer":
			if participant == nil {
				sendError(participant, conn, "join before sending an offer")
				continue
			}

			if err := participant.handleRemoteOffer(msg.SDP); err != nil {
				s.logger.Printf("handle offer: %v", err)
				sendError(participant, conn, "failed to handle WebRTC offer")
				return
			}

		case "answer":
			if participant == nil {
				sendError(participant, conn, "join before sending an answer")
				continue
			}

			if err := participant.handleRemoteAnswer(msg.SDP); err != nil {
				s.logger.Printf("handle answer: %v", err)
				sendError(participant, conn, "failed to handle WebRTC answer")
				return
			}

		case "chat":
			if participant == nil {
				sendError(participant, conn, "join before sending chat messages")
				continue
			}

			text := normalizeChatMessage(msg.Message)
			if text == "" {
				sendError(participant, conn, "message must not be empty")
				continue
			}

			participant.room.broadcastChat(participant, text)

		case "leave":
			return

		default:
			sendError(participant, conn, "unsupported message type")
		}
	}
}

func sendError(participant *participant, conn *websocket.Conn, message string) {
	payload := signalMessage{
		Type:    "error",
		Message: message,
	}

	if participant == nil {
		_ = conn.WriteJSON(payload)
		return
	}

	_ = participant.send(payload)
}

func normalizeParticipantName(input string) string {
	name := strings.TrimSpace(input)
	if name == "" {
		return "Guest"
	}

	name = strings.Map(func(r rune) rune {
		switch {
		case r < 32:
			return -1
		case r == '<' || r == '>' || r == '&':
			return -1
		default:
			return r
		}
	}, name)

	if name == "" {
		return "Guest"
	}
	if len(name) > maxNameLength {
		return name[:maxNameLength]
	}

	return name
}

func normalizeRoomName(input string) string {
	room := strings.ToLower(strings.TrimSpace(input))
	if room == "" {
		return defaultRoomName
	}

	builder := strings.Builder{}
	for _, r := range room {
		switch {
		case r >= 'a' && r <= 'z':
			builder.WriteRune(r)
		case r >= '0' && r <= '9':
			builder.WriteRune(r)
		case r == '-' || r == '_':
			builder.WriteRune(r)
		case r == ' ':
			builder.WriteRune('-')
		}

		if builder.Len() >= maxRoomLength {
			break
		}
	}

	if builder.Len() == 0 {
		return defaultRoomName
	}

	return builder.String()
}

func normalizeChatMessage(input string) string {
	text := strings.TrimSpace(input)
	if text == "" {
		return ""
	}

	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 32:
			return -1
		default:
			return r
		}
	}, text)

	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}

	runes := []rune(text)
	if len(runes) > maxChatLength {
		return string(runes[:maxChatLength])
	}

	return text
}

func randomID() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "guest"
	}

	return hex.EncodeToString(buf)
}

type roomManager struct {
	mu    sync.Mutex
	rooms map[string]*room
}

func newRoomManager() *roomManager {
	return &roomManager{
		rooms: make(map[string]*room),
	}
}

func (m *roomManager) getOrCreate(name string) *room {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing, ok := m.rooms[name]
	if ok {
		return existing
	}

	created := &room{
		manager:      m,
		name:         name,
		participants: make(map[string]*participant),
		publications: make(map[string]*publishedTrack),
	}
	m.rooms[name] = created
	return created
}

func (m *roomManager) removeIfEmpty(target *room) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if current, ok := m.rooms[target.name]; ok && current == target && target.isEmpty() {
		delete(m.rooms, target.name)
	}
}
