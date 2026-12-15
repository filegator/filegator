package api

import "time"

// ApplySecuritySettings copies the security values that long-lived objects are
// built from at boot into those objects. The admin settings handler calls it
// after a save, so a change to the IP lists, the trusted header, the lockout
// threshold or the session lifetime takes effect without a restart.
//
// secure_cookies is deliberately absent: it is baked into the cookie flags at
// startup and documented as needing a restart.
func (s *Server) ApplySecuritySettings() error {
	cfg := s.Config.Get()
	if s.IPFilter != nil {
		if err := s.IPFilter.Reload(
			cfg.Security.IPAllowlist,
			cfg.Security.IPDenylist,
			cfg.Security.TrustedIPHeader,
		); err != nil {
			return err
		}
	}
	if s.Lockout != nil {
		s.Lockout.Reload(cfg.LockoutAttempts, time.Duration(cfg.LockoutTimeout)*time.Second)
	}
	if s.Sessions != nil {
		s.Sessions.SetTTL(time.Duration(cfg.Security.SessionTTL) * time.Second)
	}
	return nil
}
