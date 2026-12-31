package profile

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/shady2k/nocx/internal/storage"
)

// ProfileRepository is the persistence interface for SSH profile CRUD.
type ProfileRepository interface {
	LoadProfiles() ([]SSHProfile, error)
	CreateProfile(p SSHProfile) error
	UpdateProfile(p SSHProfile) error
	DeleteProfile(id string) error
}

// GroupRepository is the persistence interface for profile group CRUD.
type GroupRepository interface {
	LoadGroups() ([]ProfileGroup, error)
	CreateGroup(g ProfileGroup) error
	UpdateGroup(g ProfileGroup) error
	DeleteGroup(id string) error
}

// JSONStore persists profiles, groups and agent role choices in one JSON document.
type JSONStore struct {
	docStore storage.DocumentStore
	fileName string
	mu       sync.Mutex
}

// NewJSONStore creates a JSONStore rooted at path (convenience constructor
// used by tests and simple wiring). The path's directory component becomes
// the DocumentStore root; the file component is the document name.
func NewJSONStore(path string) *JSONStore {
	return &JSONStore{
		docStore: storage.NewDocumentStore(filepath.Dir(path)),
		fileName: filepath.Base(path),
	}
}

// NewJSONStoreWithDocStore creates a JSONStore that reads and writes the
// named document through the given DocumentStore. Prefer this constructor
// when the DocumentStore is shared across multiple modules (composition-root
// wiring per AD-8).
func NewJSONStoreWithDocStore(docStore storage.DocumentStore, fileName string) *JSONStore {
	return &JSONStore{docStore: docStore, fileName: fileName}
}

type storeData struct {
	Profiles []SSHProfile   `json:"profiles,omitempty"`
	Groups   []ProfileGroup `json:"groups,omitempty"`
	// Roles holds independent choices for each agent.
	Roles []RoleAssignment `json:"roles,omitempty"`
	// AnsweringAgent is the connector ID chosen to answer questions; empty
	// defers to the composition root's default harness.
	AnsweringAgent string `json:"answeringAgent,omitempty"`
	// ImportBatch is the last credential batch published with the profiles.
	// Only a later Vault import may supersede it after recovery has settled it.
	ImportBatch string `json:"importBatch,omitempty"`
}

func (s *JSONStore) load() (*storeData, error) {
	var d storeData
	found, err := s.docStore.Read(s.fileName, &d)
	if err != nil {
		return nil, fmt.Errorf("read profile store: %w", err)
	}
	if !found {
		return &storeData{}, nil
	}
	return &d, nil
}

// writeLocked marshals d to JSON and writes it through the DocumentStore.
// The caller MUST hold s.mu.
func (s *JSONStore) writeLocked(d *storeData) error {
	return s.docStore.Write(s.fileName, d)
}

// LoadAll returns the full document state — all profiles and groups.
// Used by the domain service for atomic import operations, where the
// caller needs a consistent snapshot of the entire store.
func (s *JSONStore) LoadAll() (*storeData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

// WriteAll atomically replaces the entire store document. Used by the
// domain service for transactional import: build the new document in
// memory, validate it whole, write once.
func (s *JSONStore) WriteAll(d *storeData) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked(d)
}

// ConfirmImport checks the marker and durably republishes a matching document.
// A previous rename can be visible after a directory-sync failure. Vault may
// discard its journal only after the profile store confirms durability.
func (s *JSONStore) ConfirmImport(batch string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil || d.ImportBatch != batch {
		return false, err
	}
	if err := s.writeLocked(d); err != nil {
		return false, err
	}
	return true, nil
}

func (s *JSONStore) LoadProfiles() ([]SSHProfile, error) {
	d, err := s.load()
	if err != nil {
		return nil, err
	}
	// Profiles already on disk in the old dense shape (written before the
	// presence-aware format) load with every field implicitly "not set" —
	// zero/false values become nil pointers. This is correct behaviour: the
	// old format could not distinguish "explicitly false" from "absent", so
	// inheriting the group default is the right fallback. No migration shim
	// is needed per AGENTS.md — this is a greenfield project.
	for i := range d.Profiles {
		if d.Profiles[i].Options.BehaviorOnSessionEnd != nil {
			d.Profiles[i].BehaviorOnSessionEnd = *d.Profiles[i].Options.BehaviorOnSessionEnd
		}
	}
	// An absent profile document means there are no profiles. Return the
	// collection shape the RPC contract expects, not nil (which JSON encodes
	// as null and breaks renderer consumers that map over the list).
	if d.Profiles == nil {
		d.Profiles = []SSHProfile{}
	}
	return d.Profiles, nil
}

// ErrProfileIDRequired, ErrProfileExists and ErrProfileNotFound make
// create and update distinguishable.
var (
	ErrProfileIDRequired = errors.New("profile ID is required")
	ErrProfileExists     = errors.New("profile already exists")
	ErrProfileNotFound   = errors.New("profile not found")
)

// CreateProfile stores a new profile. It refuses an empty ID, a value outside
// the auth vocabulary, and refuses to overwrite an existing one.
func (s *JSONStore) CreateProfile(p SSHProfile) error {
	if p.ID == "" {
		return ErrProfileIDRequired
	}
	if err := p.Validate(); err != nil {
		return fmt.Errorf("%s: %w", p.ID, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	d, err := s.load()
	if err != nil {
		return err
	}
	for _, existing := range d.Profiles {
		if existing.ID == p.ID {
			return fmt.Errorf("%s: %w", p.ID, ErrProfileExists)
		}
	}
	// Sync BehaviorOnSessionEnd from Base to Options for storage.
	if p.BehaviorOnSessionEnd != "" {
		v := p.BehaviorOnSessionEnd
		p.Options.BehaviorOnSessionEnd = &v
	} else {
		p.Options.BehaviorOnSessionEnd = nil
	}
	d.Profiles = append(d.Profiles, p)
	return s.writeLocked(d)
}

// UpdateProfile replaces a stored profile. It fails if the profile does not
// exist — unlike the old SaveProfile, which silently created one — and refuses
// a value outside the auth vocabulary, which is the same rule CreateProfile
// applies because profiles.patch reaches the store through this door too.
func (s *JSONStore) UpdateProfile(p SSHProfile) error {
	if p.ID == "" {
		return ErrProfileIDRequired
	}
	if err := p.Validate(); err != nil {
		return fmt.Errorf("%s: %w", p.ID, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	d, err := s.load()
	if err != nil {
		return err
	}
	// Sync BehaviorOnSessionEnd from Base to Options for storage.
	if p.BehaviorOnSessionEnd != "" {
		v := p.BehaviorOnSessionEnd
		p.Options.BehaviorOnSessionEnd = &v
	} else {
		p.Options.BehaviorOnSessionEnd = nil
	}
	for i, existing := range d.Profiles {
		if existing.ID == p.ID {
			d.Profiles[i] = p
			return s.writeLocked(d)
		}
	}
	return fmt.Errorf("%s: %w", p.ID, ErrProfileNotFound)
}

func (s *JSONStore) DeleteProfile(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	d, err := s.load()
	if err != nil {
		return err
	}
	for i, existing := range d.Profiles {
		if existing.ID == id {
			d.Profiles = append(d.Profiles[:i], d.Profiles[i+1:]...)
			return s.writeLocked(d)
		}
	}
	return nil
}

func (s *JSONStore) LoadGroups() ([]ProfileGroup, error) {
	d, err := s.load()
	if err != nil {
		return nil, err
	}
	return d.Groups, nil
}

// ErrGroupIDRequired, ErrGroupExists and ErrGroupNotFound make
// create and update distinguishable.
var (
	ErrGroupIDRequired = errors.New("group ID is required")
	ErrGroupExists     = errors.New("group already exists")
	ErrGroupNotFound   = errors.New("group not found")
)

// CreateGroup stores a new group. It refuses an empty ID and refuses
// to overwrite an existing one. It also validates that the group's defaults
// contain no unknown keys.
func (s *JSONStore) CreateGroup(g ProfileGroup) error {
	if g.ID == "" {
		return ErrGroupIDRequired
	}
	if g.Defaults != nil {
		if err := g.Defaults.Validate(); err != nil {
			return fmt.Errorf("%s: %w", g.ID, err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	d, err := s.load()
	if err != nil {
		return err
	}
	for _, existing := range d.Groups {
		if existing.ID == g.ID {
			return fmt.Errorf("%s: %w", g.ID, ErrGroupExists)
		}
	}
	d.Groups = append(d.Groups, g)
	// Validate the group tree with the new group included.
	if err := ValidateGroupTree(d.Groups); err != nil {
		return err
	}
	return s.writeLocked(d)
}

// UpdateGroup replaces a stored group. It fails if the group does not exist.
// It also validates that the updated defaults contain no unknown keys.
func (s *JSONStore) UpdateGroup(g ProfileGroup) error {
	if g.ID == "" {
		return ErrGroupIDRequired
	}
	if g.Defaults != nil {
		if err := g.Defaults.Validate(); err != nil {
			return fmt.Errorf("%s: %w", g.ID, err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	d, err := s.load()
	if err != nil {
		return err
	}
	for i, existing := range d.Groups {
		if existing.ID == g.ID {
			d.Groups[i] = g
			// Validate the updated group tree.
			if err := ValidateGroupTree(d.Groups); err != nil {
				return err
			}
			return s.writeLocked(d)
		}
	}
	return fmt.Errorf("%s: %w", g.ID, ErrGroupNotFound)
}

func (s *JSONStore) DeleteGroup(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	d, err := s.load()
	if err != nil {
		return err
	}
	for i, existing := range d.Groups {
		if existing.ID == id {
			d.Groups = append(d.Groups[:i], d.Groups[i+1:]...)
			return s.writeLocked(d)
		}
	}
	return nil
}

// DeleteGroupAtomic removes a group and promotes its children to root
// in a single atomic write. Returns ErrGroupNotFound when the group
// does not exist.
func (s *JSONStore) DeleteGroupAtomic(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	d, err := s.load()
	if err != nil {
		return err
	}

	found := false
	for i, existing := range d.Groups {
		if existing.ID == id {
			d.Groups = append(d.Groups[:i], d.Groups[i+1:]...)
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("%s: %w", id, ErrGroupNotFound)
	}

	// Promote children to root.
	for i := range d.Groups {
		if d.Groups[i].ParentGroupID == id {
			d.Groups[i].ParentGroupID = ""
		}
	}

	// Validate the mutated tree before writing.
	if err := ValidateGroupTree(d.Groups); err != nil {
		return err
	}

	return s.writeLocked(d)
}

// ApplyGroups applies one or more group updates atomically: loads the full
// document, applies every change in memory under a single lock, validates the
// group tree, and writes once. Returns ErrGroupNotFound when any group ID in
// the slice does not exist in the current store.
func (s *JSONStore) ApplyGroups(groups []ProfileGroup) error {
	if len(groups) == 0 {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	d, err := s.load()
	if err != nil {
		return err
	}

	// Validate and apply each change. All validation runs under the same lock
	// so the state seen during validation is exactly the state that gets written.
	byID := make(map[string]int, len(d.Groups))
	for i, g := range d.Groups {
		byID[g.ID] = i
	}

	for _, g := range groups {
		if g.ID == "" {
			return ErrGroupIDRequired
		}
		if g.Defaults != nil {
			if err := g.Defaults.Validate(); err != nil {
				return fmt.Errorf("%s: %w", g.ID, err)
			}
		}
		idx, ok := byID[g.ID]
		if !ok {
			return fmt.Errorf("%s: %w", g.ID, ErrGroupNotFound)
		}
		d.Groups[idx] = g
	}

	// Validate the mutated tree before writing.
	if err := ValidateGroupTree(d.Groups); err != nil {
		return err
	}

	return s.writeLocked(d)
}

// LoadRoleAssignments returns every stored role assignment (bead
// nocx-e6kn2). Never nil: a store with no assignments returns an empty
// slice — the wire's roles.list still lists every role, null-assigned.
func (s *JSONStore) LoadRoleAssignments() ([]RoleAssignment, error) {
	d, err := s.load()
	if err != nil {
		return nil, err
	}
	return d.Roles, nil
}

// LoadAnsweringAgent returns the selected answering agent ID, or empty when
// no choice has been recorded yet.
func (s *JSONStore) LoadAnsweringAgent() (string, error) {
	d, err := s.load()
	if err != nil {
		return "", err
	}
	return d.AnsweringAgent, nil
}

// AssignRole replaces or clears one agent's choice without touching another.
// Assigning the answering role also selects that agent as the active answering
// connector, preserving it when clearing the model back to the agent default.
func (s *JSONStore) AssignRole(a RoleAssignment) error {
	if err := ValidateRoleAssignment(a); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return err
	}
	selectChanged := false
	if a.Role == RoleAnswering && d.AnsweringAgent != a.AgentID {
		d.AnsweringAgent = a.AgentID
		selectChanged = true
	}
	for i, existing := range d.Roles {
		if existing.Role == a.Role && existing.AgentID == a.AgentID {
			if a.Model == "" {
				d.Roles = append(d.Roles[:i], d.Roles[i+1:]...)
			} else {
				d.Roles[i] = a
			}
			return s.writeLocked(d)
		}
	}
	if a.Model == "" {
		if selectChanged {
			return s.writeLocked(d)
		}
		return nil
	}
	d.Roles = append(d.Roles, a)
	return s.writeLocked(d)
}

// LoadConnectionSnapshot returns one locked copy of profiles and groups.
func (s *JSONStore) LoadConnectionSnapshot() (ConnectionSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.load()
	if err != nil {
		return ConnectionSnapshot{}, err
	}
	return ConnectionSnapshot{Profiles: d.Profiles, Groups: d.Groups}, nil
}

// ReplaceConnectionSnapshot validates and replaces profiles and groups in one
// document write, preserving any credential metadata carried by profiles.
func (s *JSONStore) ReplaceConnectionSnapshot(snapshot ConnectionSnapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateGroupTree(snapshot.Groups); err != nil {
		return err
	}
	groupIDs := make(map[string]struct{}, len(snapshot.Groups))
	for _, group := range snapshot.Groups {
		groupIDs[group.ID] = struct{}{}
	}
	for _, p := range snapshot.Profiles {
		if p.Group == "" {
			continue
		}
		if _, ok := groupIDs[p.Group]; !ok {
			return fmt.Errorf("profile %q references unknown group %q", p.ID, p.Group)
		}
	}
	// Defensive: validate every stored forward list through the single authority.
	for _, p := range snapshot.Profiles {
		if p.Options.Forwards != nil && len(*p.Options.Forwards) > 0 {
			if err := ValidForwards(*p.Options.Forwards); err != nil {
				return fmt.Errorf("profile %q: %w", p.ID, err)
			}
		}
	}
	d, err := s.load()
	if err != nil {
		return err
	}
	d.Profiles = snapshot.Profiles
	d.Groups = snapshot.Groups
	return s.writeLocked(d)
}
