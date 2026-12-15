package snippet

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/shady2k/nocx/internal/storage"
)

const DocumentName = "snippets.json"

// Module declares this document's own monotonic schema version (ADR-0011 §6).
// One version, no migrations: the format is new, and a chain grows when a
// format changes rather than in anticipation.
var Module = storage.Module{Name: "snippets", Current: 1}

type Store interface {
	LoadAll() ([]Snippet, error)
	SaveAll(snippets []Snippet) error
	// Exists reports whether the document is on disk. Seeding keys off
	// creation, not emptiness (design §5.3).
	Exists() (bool, error)
}

type JSONStore struct {
	docStore storage.DocumentStore
	fileName string
	mu       sync.Mutex
}

func NewJSONStore(docStore storage.DocumentStore, fileName string) *JSONStore {
	return &JSONStore{docStore: docStore, fileName: fileName}
}

type storeData struct {
	SchemaVersion storage.SchemaVersion `json:"schemaVersion"`
	Snippets      []storedSnippet       `json:"snippets"`
}

// The disk format can carry fields from a host integration that are opaque to
// the library. Only the document codec sees them.
type storedSnippet Snippet

func (s *storedSnippet) UnmarshalJSON(data []byte) error {
	var known Snippet
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	delete(fields, "id")
	delete(fields, "title")
	delete(fields, "body")
	if len(fields) > 0 {
		known.extra = fields
	}
	*s = storedSnippet(known)
	return nil
}

func (s storedSnippet) MarshalJSON() ([]byte, error) {
	known, err := json.Marshal(Snippet(s))
	if err != nil || len(s.extra) == 0 {
		return known, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(known, &fields); err != nil {
		return nil, err
	}
	for key, value := range s.extra {
		fields[key] = value
	}
	return json.Marshal(fields)
}

// readLocked reads the raw document, runs it through the module's version
// protocol, then decodes. Caller holds s.mu.
func (s *JSONStore) readLocked() (storeData, bool, error) {
	var raw json.RawMessage
	found, err := s.docStore.Read(s.fileName, &raw)
	if err != nil {
		return storeData{}, false, fmt.Errorf("read snippet store: %w", err)
	}
	if !found {
		return storeData{}, false, nil
	}
	var probe struct {
		SchemaVersion storage.SchemaVersion `json:"schemaVersion"`
	}
	if err = json.Unmarshal(raw, &probe); err != nil {
		return storeData{}, false, fmt.Errorf("read snippet store: %w", err)
	}
	migrated, err := Module.Migrate(raw, probe.SchemaVersion)
	if err != nil {
		return storeData{}, false, err
	}
	var d storeData
	if err = json.Unmarshal(migrated, &d); err != nil {
		return storeData{}, false, fmt.Errorf("read snippet store: %w", err)
	}
	return d, true, nil
}

func (s *JSONStore) LoadAll() ([]Snippet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, found, err := s.readLocked()
	if err != nil {
		return nil, err
	}
	if !found || d.Snippets == nil {
		return []Snippet{}, nil
	}
	out := make([]Snippet, len(d.Snippets))
	for i, record := range d.Snippets {
		out[i] = Snippet(record)
	}
	return out, nil
}

func (s *JSONStore) SaveAll(snippets []Snippet) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	records := make([]storedSnippet, len(snippets))
	for i, value := range snippets {
		records[i] = storedSnippet(value)
	}
	if err := s.docStore.Write(s.fileName, storeData{
		SchemaVersion: Module.Current,
		Snippets:      records,
	}); err != nil {
		return fmt.Errorf("write snippet store: %w", err)
	}
	return nil
}

func (s *JSONStore) Exists() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, found, err := s.readLocked()
	return found, err
}
