// Package api holds the JSON shapes of the admin API: what `pforte top`,
// the CLI and other programs (a benchmark, say) read from a running
// Pforte.
package api

import "time"

// Status is everything `GET /v1/status` tells: the model, the queue, the
// clients, the memory and the latest requests.
type Status struct {
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
	Now       time.Time `json:"now"`
	Listen    string    `json:"listen"`

	// Model is the loaded model, nil when none is.
	Model *ModelState `json:"model"`
	// Loading is set while a model loads (or waits for memory to load).
	Loading *Loading `json:"loading"`
	// Stopping is true while a model is being stopped.
	Stopping bool `json:"stopping"`
	// Slots is how many requests the loaded model works on at once.
	Slots int `json:"slots"`
	// IdleStopAt is when the model will be stopped if nobody asks for it.
	IdleStopAt      *time.Time `json:"idle_stop_at"`
	IdleStopSeconds int        `json:"idle_stop_seconds"`

	Running []Ticket `json:"running"`
	Leases  []Ticket `json:"leases"`
	// Waiting is in the order the tickets will be served.
	Waiting []Ticket `json:"waiting"`

	Clients []Client  `json:"clients"`
	Recent  []Request `json:"recent"`
	Totals  Counters  `json:"totals"`

	Memory       *Memory     `json:"memory"`
	MemoryError  string      `json:"memory_error,omitempty"`
	LastEviction *Eviction   `json:"last_eviction"`
	Models       []ModelInfo `json:"models"`
}

// ModelState is the loaded model.
type ModelState struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// State is "ready", or "unverified": still running from before a
	// restart of the Pforte or after a failed request, checked before the
	// next one.
	State string    `json:"state"`
	Since time.Time `json:"since"`
	// LingersUntil is set while others wait for another model and this one
	// stays loaded for the next request of the client LingersFor.
	LingersUntil *time.Time `json:"lingers_until,omitempty"`
	LingersFor   string     `json:"lingers_for,omitempty"`
}

// Loading is a model on its way.
type Loading struct {
	Model string    `json:"model"`
	Name  string    `json:"name"`
	Since time.Time `json:"since"`
	// Reason says why it waits (for free memory, say); empty while it loads.
	Reason string `json:"reason,omitempty"`
}

// Ticket is one request or lease, running or waiting.
type Ticket struct {
	ID          uint64     `json:"id"`
	Kind        string     `json:"kind"` // "request" or "lease"
	Client      string     `json:"client"`
	ClientLabel string     `json:"client_label"`
	Priority    int        `json:"priority"`
	Model       string     `json:"model"`
	Since       time.Time  `json:"since"`
	GrantedAt   *time.Time `json:"granted_at,omitempty"`
	// Reason says why a ticket waits.
	Reason string `json:"reason,omitempty"`

	// Requests only, what is known while they run.
	Path         string     `json:"path,omitempty"`
	Stream       bool       `json:"stream,omitempty"`
	FirstTokenAt *time.Time `json:"first_token_at,omitempty"`
	// Chunks counts the streamed pieces of the answer so far: about one
	// per token, fewer with speculative decoding.
	Chunks    int64 `json:"chunks,omitempty"`
	TokensIn  int64 `json:"tokens_in,omitempty"`
	TokensOut int64 `json:"tokens_out,omitempty"`
}

// Client is a client with its settings and what it did since the start.
type Client struct {
	Name        string     `json:"name"`
	Label       string     `json:"label"`
	Priority    int        `json:"priority"`
	MaxParallel int        `json:"max_parallel"`
	Active      bool       `json:"active"`
	KeyHint     string     `json:"key_hint"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`

	Running int      `json:"running"`
	Waiting int      `json:"waiting"`
	Stats   Counters `json:"stats"`
}

// Counters add up requests since the start of the Pforte.
type Counters struct {
	Requests  int64 `json:"requests"`
	Errors    int64 `json:"errors"`
	TokensIn  int64 `json:"tokens_in"`
	TokensOut int64 `json:"tokens_out"`
	// QueueMs and BusyMs sum up the time waited for a slot and the time
	// the requests held one.
	QueueMs int64 `json:"queue_ms"`
	BusyMs  int64 `json:"busy_ms"`
}

// Request is one finished request.
type Request struct {
	At         time.Time `json:"at"`
	Client     string    `json:"client"`
	Model      string    `json:"model"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	Stream     bool      `json:"stream"`
	QueueMs    int64     `json:"queue_ms"`
	DurationMs int64     `json:"duration_ms"`
	// TTFTMs is the time from the grant to the first token of a streamed
	// answer; zero when unknown.
	TTFTMs    int64 `json:"ttft_ms"`
	TokensIn  int64 `json:"tokens_in"`
	TokensOut int64 `json:"tokens_out"`
}

// Memory is a reading of the RAM and, with an amdgpu card, of the GPU.
type Memory struct {
	RAMTotal     int64  `json:"ram_total"`
	RAMAvailable int64  `json:"ram_available"`
	GPU          bool   `json:"gpu"`
	Card         string `json:"card,omitempty"`
	VRAMTotal    int64  `json:"vram_total,omitempty"`
	VRAMUsed     int64  `json:"vram_used,omitempty"`
	GTTTotal     int64  `json:"gtt_total,omitempty"`
	GTTUsed      int64  `json:"gtt_used,omitempty"`
}

// Eviction is when the memory guard stopped a model because the RAM ran short.
type Eviction struct {
	At             time.Time `json:"at"`
	Model          string    `json:"model"`
	AvailableBytes int64     `json:"available_bytes"`
}

// ModelInfo is a model of the configuration.
type ModelInfo struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Aliases    []string `json:"aliases"`
	Slots      int      `json:"slots"`
	NeedsGB    float64  `json:"needs_gb"`
	Upstream   string   `json:"upstream"`
	Cmd        []string `json:"cmd,omitempty"`
	Start      []string `json:"start,omitempty"`
	Stop       []string `json:"stop,omitempty"`
	ConfigHash string   `json:"config_hash"`
}

// ClientActivity is how many requests a client made in a span of time.
type ClientActivity struct {
	Client   string `json:"client"`
	Label    string `json:"label"`
	Requests int    `json:"requests"`
}

// NewClient is the body of `POST /v1/clients`.
type NewClient struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	Priority    *int   `json:"priority,omitempty"`
	MaxParallel *int   `json:"max_parallel,omitempty"`
}

// ClientPatch is the body of `PATCH /v1/clients/{name}`.
type ClientPatch struct {
	Label       *string `json:"label,omitempty"`
	Priority    *int    `json:"priority,omitempty"`
	MaxParallel *int    `json:"max_parallel,omitempty"`
	Active      *bool   `json:"active,omitempty"`
}

// ClientWithKey answers the creation of a client or a new key: the only
// time the key is shown.
type ClientWithKey struct {
	Client Client `json:"client"`
	Key    string `json:"key"`
}

// NewLease is the body of `POST /v1/leases`.
type NewLease struct {
	Client     string `json:"client"`
	Model      string `json:"model"`
	TTLSeconds int    `json:"ttl_seconds,omitempty"`
}

// Lease holds a model loaded for a client without taking a slot.
type Lease struct {
	ID     uint64 `json:"id"`
	Client string `json:"client"`
	Model  string `json:"model"`
	// State is "waiting", "ready" or "failed".
	State     string    `json:"state"`
	Reason    string    `json:"reason,omitempty"`
	Error     string    `json:"error,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Error is how the admin API reports a failure.
type Error struct {
	Error  string            `json:"error"`
	Fields map[string]string `json:"fields,omitempty"`
}
