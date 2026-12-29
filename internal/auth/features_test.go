package auth

import (
	"path/filepath"
	"testing"
)

func TestFeaturePolicyPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	s, err := NewStore(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	for id, role := range map[int64]Role{2: RoleUser, 3: RoleLearner, 4: RoleAdmin, 5: RoleJobseeker} {
		if err = s.AddUser(id, "user", role); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"photos", "studio", "pdf", "monitor", "search", "media", "cloud"} {
		if !s.Allows(1, f) || s.Allows(2, f) == (f == "cloud") || s.Allows(3, f) || s.Allows(5, f) || s.Allows(9, f) {
			t.Fatal(f)
		}
		if s.SetFeature(4, 2, f, false) == nil || s.SetFeature(2, 2, f, true) == nil || s.SetFeature(1, 1, f, true) == nil || s.SetFeature(1, 3, f, true) == nil {
			t.Fatal("role escalation", f)
		}
		if err = s.SetFeature(1, 2, f, f == "cloud"); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.AddUser(2, "renamed", RoleUser); err != nil {
		t.Fatal(err)
	}
	s, err = NewStore(path, 1)
	if err != nil || s.Allows(2, "photos") || !s.Allows(2, "cloud") || s.IsAdmin(2) || s.Allows(2, "unknown") {
		t.Fatal("inconsistent access")
	}
	if s.AddUser(1, "", RoleUser) == nil {
		t.Fatal("owner demotion")
	}
	if err = s.BindGitHubLogin(2, "example", RoleLearner); err != nil || s.Allows(2, "cloud") {
		t.Fatal("grant survived role change")
	}
	if err = s.AddUser(2, "", RoleUser); err != nil || s.Allows(2, "cloud") {
		t.Fatal("cloud access resurrected")
	}
	s.filePath = filepath.Dir(path)
	if s.SetFeature(1, 2, "cloud", true) == nil || s.Allows(2, "cloud") {
		t.Fatal("failed writes must roll back")
	}
}
