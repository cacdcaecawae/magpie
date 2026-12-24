package plugin

import "sync"

// CodexInstallation holds only UUIDs from known fields of one turn.
// Incomplete distinguishes a malformed or oversized value from no UUID.
type CodexInstallation struct {
	Transport  string           `json:"transport"`
	Reused     bool             `json:"reused,omitempty"`
	IDs        []InstallationID `json:"ids"`
	Incomplete bool             `json:"incomplete,omitempty"`
}

type InstallationID struct {
	Field string `json:"field"`
	UUID  string `json:"uuid"`
}

// CodexInstallations belongs to one request. A transport can report a
// write from another goroutine, even after the request has finished.
type CodexInstallations struct {
	Inbound CodexInstallation
	mu      sync.Mutex
	writes  []CodexInstallation
	more    int
	closed  bool
}

func (c *CodexInstallations) Wrote(sent CodexInstallation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if len(c.writes) == 8 {
		c.more++
		return
	}
	c.writes = append(c.writes, sent)
}

func (c *CodexInstallations) finish() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.writes == nil {
		c.writes = []CodexInstallation{}
	}
	out := map[string]any{"inbound": c.Inbound, "outbound": c.writes, "more": c.more}
	// A kept socket can outlive the turn that opened it.
	c.Inbound, c.writes = CodexInstallation{}, nil
	return out
}
