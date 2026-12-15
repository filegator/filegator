package api

// StartupNote describes something the current start created or could not
// resolve. The notes name absolute paths, so they are served only to
// authenticated administrators.
type StartupNote struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
	Text string `json:"text"`
}

// SetStartupNotes installs the source of startup notes. The notes are recorded
// during startup and read when an administrator asks for status.
func (s *Server) SetStartupNotes(notes func() []StartupNote) {
	s.startupNotes = notes
}

// StartupNotes returns the current start's administrator notes.
func (s *Server) StartupNotes() []StartupNote {
	if s.startupNotes == nil {
		return nil
	}
	return s.startupNotes()
}
