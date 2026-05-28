package server

type signalMessage struct {
	Type          string                `json:"type"`
	Room          string                `json:"room,omitempty"`
	Name          string                `json:"name,omitempty"`
	ParticipantID string                `json:"participantId,omitempty"`
	SDP           string                `json:"sdp,omitempty"`
	Message       string                `json:"message,omitempty"`
	SentAt        string                `json:"sentAt,omitempty"`
	Participants  []participantSnapshot `json:"participants,omitempty"`
}

type participantSnapshot struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
