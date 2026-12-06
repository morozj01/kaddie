// Package catalog is kaddie-tools' tool registry and the catalog it serves
// (kaddie-tools tab §9, design "Built-in tool registry"). Each tool package
// exports a table of Builtins; the catalog is those tables in code order, its
// hash is sha256 over the canonical JSON of the tool list, and a Store keeps
// the catalogs a replica has served so a call that names an older hash is
// still honoured when its tool's definition didn't change (TT2).
package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/morozj01/kaddie/pkg/canonicaljson"
	"github.com/morozj01/kaddie/pkg/tools/api"
	"github.com/morozj01/kaddie/pkg/tools/schema"
)

// Call is what a tool receives. Session and Run come from the authenticated
// request's headers, never from the arguments.
type Call struct {
	Session, Run string
	Args         json.RawMessage
}

// Result is what a tool returns. The server truncates Content to
// maxResultBytes, so a tool never does.
type Result struct {
	ContentType string
	Content     string
	api.Attribution
}

// Handler runs one validated call. An error is mapped by the server: an
// *api.Error is used as is, a redaction failure becomes RedactionFailed, and
// anything else becomes Internal.
type Handler func(ctx context.Context, c Call) (Result, error)

// Builtin is one built-in tool: its definition and its code.
type Builtin struct {
	Def    api.ToolDef
	Handle Handler
	// MaxArgumentBytes, when set, replaces the configured per-call argument
	// cap for this tool. Proposal tools set it: tools.defaults.limits caps
	// what reaches a source, while a proposal is bounded by the request cap
	// that fits the largest one (§13.1, base §4.1).
	MaxArgumentBytes int
}

// Entry is a Builtin as the catalog holds it.
type Entry struct {
	Def api.ToolDef
	// DefHash is sha256 over the canonical JSON of Def.
	DefHash string
	Schema  *schema.Schema
	Handle  Handler
	// MaxArgumentBytes is the Builtin's own cap; zero means the configured one.
	MaxArgumentBytes int
}

// WireNamePattern is §9.2's rule for every wire name.
var WireNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// Catalog is an immutable tool list with its hash.
type Catalog struct {
	hash        string
	tools       []api.ToolDef
	unavailable []api.Unavailable
	entries     map[string]*Entry
}

// New builds a catalog from builtins, in order. It refuses a wire name that
// breaks §9.2, two tools with one wire name, a built-in whose name holds
// "__", and a schema that doesn't compile.
func New(builtins []Builtin, unavailable []api.Unavailable) (*Catalog, error) {
	c := &Catalog{
		tools:       make([]api.ToolDef, 0, len(builtins)),
		unavailable: append([]api.Unavailable{}, unavailable...),
		entries:     make(map[string]*Entry, len(builtins)),
	}
	for _, b := range builtins {
		d := b.Def
		if d.Kind == "" {
			d.Kind = api.KindBuiltin
		}
		if d.DisplayName == "" {
			d.DisplayName = d.WireName
		}
		switch {
		case !WireNamePattern.MatchString(d.WireName):
			return nil, fmt.Errorf("tool wire name %q does not match %s", d.WireName, WireNamePattern)
		case d.Kind == api.KindBuiltin && containsDoubleUnderscore(d.WireName):
			return nil, fmt.Errorf("built-in tool %q: a built-in name may not contain \"__\"", d.WireName)
		case b.Handle == nil:
			return nil, fmt.Errorf("tool %q has no handler", d.WireName)
		}
		if _, dup := c.entries[d.WireName]; dup {
			return nil, fmt.Errorf("two tools share the wire name %q", d.WireName)
		}
		sch, err := schema.Compile(d.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("tool %q: %w", d.WireName, err)
		}
		h, err := hashOf(d)
		if err != nil {
			return nil, err
		}
		c.entries[d.WireName] = &Entry{Def: d, DefHash: h, Schema: sch, Handle: b.Handle, MaxArgumentBytes: b.MaxArgumentBytes}
		c.tools = append(c.tools, d)
	}
	hash, err := Hash(c.tools)
	if err != nil {
		return nil, err
	}
	c.hash = hash
	return c, nil
}

func containsDoubleUnderscore(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '_' && s[i+1] == '_' {
			return true
		}
	}
	return false
}

// Hash is "sha256:<hex>" over the canonical JSON of tools.
func Hash(tools []api.ToolDef) (string, error) {
	return hashOf(tools)
}

func hashOf(v any) (string, error) {
	b, err := canonicaljson.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("canonical JSON of the tool list: %w", err)
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Hash returns the catalog's hash.
func (c *Catalog) Hash() string { return c.hash }

// API returns the catalog as GET /v1/catalog serves it.
func (c *Catalog) API() api.Catalog {
	return api.Catalog{
		CatalogHash: c.hash,
		Tools:       append([]api.ToolDef{}, c.tools...),
		Unavailable: append([]api.Unavailable{}, c.unavailable...),
	}
}

// Entry returns the tool with wireName.
func (c *Catalog) Entry(wireName string) (*Entry, bool) {
	e, ok := c.entries[wireName]
	return e, ok
}

// Errors Resolve returns.
var (
	// ErrUnknownTool: the replica's current catalog has no such tool and the
	// caller holds the current catalog.
	ErrUnknownTool = errors.New("unknown tool")
	// ErrCatalogChanged: the caller's catalog is not this replica's, and the
	// tool is gone, differs, or the caller's catalog is unknown here (§9.1).
	ErrCatalogChanged = errors.New("catalog changed")
)

// historyLimit is how many catalogs a Store remembers.
const historyLimit = 16

// Store holds the current catalog and the ones before it.
type Store struct {
	mu      sync.RWMutex
	current *Catalog
	history []*Catalog // oldest first, current last
}

// NewStore returns a Store serving c.
func NewStore(c *Catalog) *Store { return &Store{current: c, history: []*Catalog{c}} }

// Current returns the catalog a new run fetches.
func (s *Store) Current() *Catalog {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current
}

// Replace makes c current. The previous catalogs stay resolvable.
func (s *Store) Replace(c *Catalog) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.hash == s.current.hash {
		s.current = c
		s.history[len(s.history)-1] = c
		return
	}
	s.current = c
	s.history = append(s.history, c)
	if len(s.history) > historyLimit {
		s.history = s.history[len(s.history)-historyLimit:]
	}
}

// Resolve finds the tool a call names, given the catalog hash the caller
// holds (§9.1 step 5). The caller's own catalog is current: serve from it. An
// older catalog this replica served: serve only a tool whose definition is
// identical now. Any other hash: ErrCatalogChanged.
func (s *Store) Resolve(wireName, hash string) (*Entry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cur, ok := s.current.entries[wireName]
	if hash == s.current.hash {
		if !ok {
			return nil, ErrUnknownTool
		}
		return cur, nil
	}
	if !ok {
		return nil, ErrCatalogChanged
	}
	for i := len(s.history) - 1; i >= 0; i-- {
		old := s.history[i]
		if old.hash != hash {
			continue
		}
		if prev, had := old.entries[wireName]; had && prev.DefHash == cur.DefHash {
			return cur, nil
		}
		return nil, ErrCatalogChanged
	}
	return nil, ErrCatalogChanged
}

// JSON is compact JSON for a tool result, with <, > and & left as they are,
// so a redaction tag reads <redacted:class:hmac8> to the model.
func JSON(v any) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}
