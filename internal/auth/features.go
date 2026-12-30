package auth

import "fmt"

// Old accounts keep local tools. Sending photos to another machine requires
// an explicit grant. This policy never turns a user into an administrator.
type FeaturePolicy struct {
	Paused     bool `json:"paused,omitempty"`
	NoChat     bool `json:"no_chat,omitempty"`
	NoEdit     bool `json:"no_edit,omitempty"`
	NoOCR      bool `json:"no_ocr,omitempty"`
	NoSearch   bool `json:"no_search,omitempty"`
	NoMonitors bool `json:"no_monitors,omitempty"`
	NoStudio   bool `json:"no_studio,omitempty"`
	NoPhotos   bool `json:"no_photos,omitempty"`
	NoPDF      bool `json:"no_pdf,omitempty"`
	NoMedia    bool `json:"no_media,omitempty"`
	Cloud      bool `json:"cloud,omitempty"`
}

func (p *FeaturePolicy) flag(name string) (*bool, bool) {
	switch name {
	case "access":
		return &p.Paused, true
	case "chat":
		return &p.NoChat, true
	case "edit":
		return &p.NoEdit, true
	case "ocr":
		return &p.NoOCR, true
	case "search":
		return &p.NoSearch, true
	case "monitor":
		return &p.NoMonitors, true
	case "studio":
		return &p.NoStudio, true
	case "photos":
		return &p.NoPhotos, true
	case "pdf":
		return &p.NoPDF, true
	case "media":
		return &p.NoMedia, true
	case "cloud":
		return &p.Cloud, false
	}
	return nil, false
}

func (s *Store) Allows(id int64, feature string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u := s.Users[id]
	if u == nil || id <= 0 || (u.Role != RoleUser && u.Role != RoleAdmin) {
		return false
	}
	flag, invert := u.Features.flag(feature)
	if flag == nil {
		return false
	}
	if id == s.adminID {
		return true
	}
	return !u.Features.Paused && *flag != invert
}

func (s *Store) SetFeature(actor, id int64, feature string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.Users[id]
	if actor <= 0 || actor != s.adminID || actor == id || u == nil || u.Role != RoleUser {
		return fmt.Errorf("требуется владелец и обычный пользователь")
	}
	next := *u
	flag, invert := next.Features.flag(feature)
	if flag == nil {
		return fmt.Errorf("неизвестное право")
	}
	*flag = enabled != invert
	s.Users[id] = &next
	if err := s.save(); err != nil {
		s.Users[id] = u
		return err
	}
	return nil
}

func (s *Store) Paused(id int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u := s.Users[id]
	return u != nil && u.Role == RoleUser && u.Features.Paused && id != s.adminID
}
