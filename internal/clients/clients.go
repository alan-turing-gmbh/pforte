// Package clients keeps the clients of the Pforte and their keys in a JSON
// file. Only the SHA-256 of a key is stored, with its last four characters
// as a hint; the key itself is shown once, when it is made.
package clients

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Client is one client of the Pforte.
type Client struct {
	Name        string     `json:"name"`
	Label       string     `json:"label"`
	Priority    int        `json:"priority"`
	MaxParallel int        `json:"max_parallel"`
	Active      bool       `json:"active"`
	KeySHA256   string     `json:"key_sha256"`
	KeyHint     string     `json:"key_hint"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
}

const (
	// DefaultPriority is the priority of a new client.
	DefaultPriority = 20
	MinPriority     = 0
	MaxPriority     = 100
	MinParallel     = 1
	MaxParallel     = 16

	keyPrefix = "pf_"
	// last_used_at is written at most this often per client
	touchEvery = time.Minute
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// ErrNotFound means there is no client of that name.
var ErrNotFound = errors.New("no such client")

// ValidationError tells which settings are wrong.
type ValidationError map[string]string

func (v ValidationError) Error() string {
	parts := make([]string, 0, len(v))
	for field, msg := range v {
		parts = append(parts, field+": "+msg)
	}
	sort.Strings(parts)
	return strings.Join(parts, "; ")
}

// Store is the file of clients, read once and written on every change.
type Store struct {
	mu      sync.Mutex
	path    string
	clients map[string]*Client
	byHash  map[string]*Client
	now     func() time.Time
}

type file struct {
	Clients []*Client `json:"clients"`
}

// Open reads the file at path; a missing file is an empty store.
func Open(path string) (*Store, error) {
	s := &Store{
		path:    path,
		clients: map[string]*Client{},
		byHash:  map[string]*Client{},
		now:     time.Now,
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, c := range f.Clients {
		if _, dup := s.clients[c.Name]; dup {
			return nil, fmt.Errorf("%s: client %q twice", path, c.Name)
		}
		s.clients[c.Name] = c
		if c.KeySHA256 != "" {
			s.byHash[c.KeySHA256] = c
		}
	}
	return s, nil
}

// List returns every client, highest priority first.
func (s *Store) List() []Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Client, 0, len(s.clients))
	for _, c := range s.clients {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Get returns a client by name.
func (s *Store) Get(name string) (Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clients[name]
	if !ok {
		return Client{}, ErrNotFound
	}
	return *c, nil
}

// Create adds a client and returns it with its key. A zero label is the
// name; nil priority and maxParallel take the defaults.
func (s *Store) Create(name, label string, priority, maxParallel *int) (Client, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &Client{
		Name:        name,
		Label:       strings.TrimSpace(label),
		Priority:    DefaultPriority,
		MaxParallel: 1,
		Active:      true,
		CreatedAt:   s.now().UTC(),
	}
	if c.Label == "" {
		c.Label = name
	}
	if priority != nil {
		c.Priority = *priority
	}
	if maxParallel != nil {
		c.MaxParallel = *maxParallel
	}
	errs := validate(c)
	if !namePattern.MatchString(name) {
		errs["name"] = "1 to 40 lowercase letters, digits or -, starting with a letter or digit"
	} else if _, taken := s.clients[name]; taken {
		errs["name"] = "is taken"
	}
	if len(errs) > 0 {
		return Client{}, "", errs
	}
	key, hash, hint, err := newKey()
	if err != nil {
		return Client{}, "", err
	}
	c.KeySHA256, c.KeyHint = hash, hint
	s.clients[name] = c
	s.byHash[hash] = c
	if err := s.save(); err != nil {
		delete(s.clients, name)
		delete(s.byHash, hash)
		return Client{}, "", err
	}
	return *c, key, nil
}

// Patch changes some settings of a client.
type Patch struct {
	Label       *string
	Priority    *int
	MaxParallel *int
	Active      *bool
}

// Update changes a client.
func (s *Store) Update(name string, p Patch) (Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clients[name]
	if !ok {
		return Client{}, ErrNotFound
	}
	next := *c
	if p.Label != nil {
		next.Label = strings.TrimSpace(*p.Label)
		if next.Label == "" {
			next.Label = name
		}
	}
	if p.Priority != nil {
		next.Priority = *p.Priority
	}
	if p.MaxParallel != nil {
		next.MaxParallel = *p.MaxParallel
	}
	if p.Active != nil {
		next.Active = *p.Active
	}
	if errs := validate(&next); len(errs) > 0 {
		return Client{}, errs
	}
	old := *c
	*c = next
	if err := s.save(); err != nil {
		*c = old
		return Client{}, err
	}
	return *c, nil
}

// RenewKey gives a client a new key; the old one stops working.
func (s *Store) RenewKey(name string) (Client, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clients[name]
	if !ok {
		return Client{}, "", ErrNotFound
	}
	key, hash, hint, err := newKey()
	if err != nil {
		return Client{}, "", err
	}
	oldHash, oldHint := c.KeySHA256, c.KeyHint
	delete(s.byHash, oldHash)
	c.KeySHA256, c.KeyHint = hash, hint
	s.byHash[hash] = c
	if err := s.save(); err != nil {
		delete(s.byHash, hash)
		c.KeySHA256, c.KeyHint = oldHash, oldHint
		s.byHash[oldHash] = c
		return Client{}, "", err
	}
	return *c, key, nil
}

// Delete removes a client.
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clients[name]
	if !ok {
		return ErrNotFound
	}
	delete(s.clients, name)
	delete(s.byHash, c.KeySHA256)
	if err := s.save(); err != nil {
		s.clients[name] = c
		s.byHash[c.KeySHA256] = c
		return err
	}
	return nil
}

// Import adds a client whose key hash is known already (a move from
// another system); the key itself stays where it was.
func (s *Store) Import(c Client) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	errs := validate(&c)
	if !namePattern.MatchString(c.Name) {
		errs["name"] = "1 to 40 lowercase letters, digits or -"
	} else if _, taken := s.clients[c.Name]; taken {
		errs["name"] = "is taken"
	}
	if len(c.KeySHA256) != 64 {
		errs["key_sha256"] = "must be 64 hex digits"
	} else if _, taken := s.byHash[c.KeySHA256]; taken {
		errs["key_sha256"] = "belongs to another client"
	}
	if len(errs) > 0 {
		return errs
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = s.now().UTC()
	}
	stored := c
	s.clients[c.Name] = &stored
	s.byHash[c.KeySHA256] = &stored
	return s.save()
}

// Authenticate finds the active client of a key and notes when it was used.
func (s *Store) Authenticate(key string) (Client, bool) {
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, keyPrefix) {
		return Client{}, false
	}
	hash := hashKey(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.byHash[hash]
	if !ok || subtle.ConstantTimeCompare([]byte(c.KeySHA256), []byte(hash)) != 1 || !c.Active {
		return Client{}, false
	}
	now := s.now().UTC()
	if c.LastUsedAt == nil || now.Sub(*c.LastUsedAt) >= touchEvery {
		c.LastUsedAt = &now
		// a lost timestamp is no reason to turn the client away
		_ = s.save()
	}
	return *c, true
}

func validate(c *Client) ValidationError {
	errs := ValidationError{}
	if c.Priority < MinPriority || c.Priority > MaxPriority {
		errs["priority"] = fmt.Sprintf("must be %d to %d", MinPriority, MaxPriority)
	}
	if c.MaxParallel < MinParallel || c.MaxParallel > MaxParallel {
		errs["max_parallel"] = fmt.Sprintf("must be %d to %d", MinParallel, MaxParallel)
	}
	if len(c.Label) > 80 {
		errs["label"] = "at most 80 characters"
	}
	return errs
}

// save writes the whole file: a temporary file, then a rename.
func (s *Store) save() error {
	f := file{Clients: make([]*Client, 0, len(s.clients))}
	for _, c := range s.clients {
		f.Clients = append(f.Clients, c)
	}
	sort.Slice(f.Clients, func(i, j int) bool { return f.Clients[i].Name < f.Clients[j].Name })
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".clients-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

// newKey makes a key: pf_ and 24 random bytes in URL-safe base64.
func newKey() (key, hash, hint string, err error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", "", "", err
	}
	key = keyPrefix + base64.RawURLEncoding.EncodeToString(b)
	return key, hashKey(key), key[len(key)-4:], nil
}

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
