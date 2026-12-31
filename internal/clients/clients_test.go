package clients

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state", "clients.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func ptr[T any](v T) *T { return &v }

func TestCreateAuthenticateAndReopen(t *testing.T) {
	s, path := open(t)
	c, key, err := s.Create("editor", "Editor on a laptop", nil, ptr(2))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, "pf_") || len(key) != 35 || c.KeyHint != key[31:] || c.Priority != DefaultPriority || c.MaxParallel != 2 {
		t.Fatalf("client = %+v, key length %d", c, len(key))
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", info.Mode(), err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), key) {
		t.Fatal("the key itself is in the file")
	}
	got, ok := s.Authenticate(" " + key + "\n")
	if !ok || got.Name != "editor" || got.LastUsedAt == nil {
		t.Fatalf("authenticate = %+v %v", got, ok)
	}
	for _, bad := range []string{"", "pf_nope", key + "x", strings.TrimPrefix(key, "pf_")} {
		if _, ok := s.Authenticate(bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Authenticate(key); !ok {
		t.Fatal("key lost after reopening")
	}
}

func TestValidation(t *testing.T) {
	s, _ := open(t)
	if _, _, err := s.Create("editor", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func() error{
		"name":         func() error { _, _, err := s.Create("Editor!", "", nil, nil); return err },
		"taken":        func() error { _, _, err := s.Create("editor", "", nil, nil); return err },
		"priority":     func() error { _, _, err := s.Create("a", "", ptr(101), nil); return err },
		"max_parallel": func() error { _, err := s.Update("editor", Patch{MaxParallel: ptr(0)}); return err },
	}
	for name, f := range cases {
		var verr ValidationError
		if err := f(); !errors.As(err, &verr) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if _, err := s.Update("nobody", Patch{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestUpdateLockRenewAndDelete(t *testing.T) {
	s, _ := open(t)
	_, key, _ := s.Create("agent", "Agent", nil, nil)
	c, err := s.Update("agent", Patch{Priority: ptr(40), Active: ptr(false), Label: ptr("  ")})
	if err != nil || c.Priority != 40 || c.Active || c.Label != "agent" {
		t.Fatalf("update = %+v %v", c, err)
	}
	if _, ok := s.Authenticate(key); ok {
		t.Fatal("a locked client got in")
	}
	_, _ = s.Update("agent", Patch{Active: ptr(true)})
	_, newKey, err := s.RenewKey("agent")
	if err != nil || newKey == key {
		t.Fatalf("renew: %v", err)
	}
	if _, ok := s.Authenticate(key); ok {
		t.Fatal("the old key still works")
	}
	if _, ok := s.Authenticate(newKey); !ok {
		t.Fatal("the new key does not work")
	}
	if err := s.Delete("agent"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Authenticate(newKey); ok || len(s.List()) != 0 {
		t.Fatal("deleted client still there")
	}
}

func TestImportKeepsTheKeyHash(t *testing.T) {
	src, _ := open(t)
	c, key, _ := src.Create("editor", "Editor", ptr(30), nil)
	dst, _ := open(t)
	c.CreatedAt = time.Time{}
	if err := dst.Import(c); err != nil {
		t.Fatal(err)
	}
	got, ok := dst.Authenticate(key)
	if !ok || got.Priority != 30 || got.CreatedAt.IsZero() {
		t.Fatalf("import = %+v %v", got, ok)
	}
	if err := dst.Import(c); err == nil {
		t.Fatal("imported twice")
	}
}

func TestListByPriority(t *testing.T) {
	s, _ := open(t)
	_, _, _ = s.Create("b", "", ptr(10), nil)
	_, _, _ = s.Create("a", "", ptr(10), nil)
	_, _, _ = s.Create("c", "", ptr(50), nil)
	var names []string
	for _, c := range s.List() {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "c,a,b" {
		t.Fatalf("order = %v", names)
	}
}
