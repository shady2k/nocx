package profile

import (
	"errors"
	"fmt"
	"maps"

	"github.com/shady2k/nocx/internal/storage"
)

// ImportResult
// ---------------------------------------------------------------------------

// ImportResult reports the outcome of an import operation.
type ImportResult struct {
	ProfilesImported int      `json:"profilesImported"`
	GroupsImported   int      `json:"groupsImported"`
	ImportErrors     []string `json:"importErrors,omitempty"`
}

// ---------------------------------------------------------------------------
// ProfileService — single write path for profiles and groups
// ---------------------------------------------------------------------------

// ProfileService provides a single write path for profiles and groups that
// every writer goes through: ordinary CRUD, the Tabby importer, the
// configuration importer. Validation lives here once, not once per caller.
type ProfileService struct {
	store *JSONStore
}

// NewProfileService creates a ProfileService backed by the given store.
func NewProfileService(store *JSONStore) *ProfileService {
	return &ProfileService{store: store}
}

// ---------------------------------------------------------------------------
// CRUD with validation
// ---------------------------------------------------------------------------

// SaveProfile creates or updates a profile.
func (s *ProfileService) SaveProfile(p SSHProfile) error {
	if p.ID == "" {
		return ErrProfileIDRequired
	}
	if p.Options.Host == "" {
		return fmt.Errorf("%s: host is required", p.ID)
	}

	// Sync BehaviorOnSessionEnd from Base to Options for storage.
	if p.BehaviorOnSessionEnd != "" {
		v := p.BehaviorOnSessionEnd
		p.Options.BehaviorOnSessionEnd = &v
	} else {
		p.Options.BehaviorOnSessionEnd = nil
	}

	// Load current state.
	storeData, err := s.store.LoadAll()
	if err != nil {
		return fmt.Errorf("load store: %w", err)
	}

	// Check if this is a create or update.
	for i, existing := range storeData.Profiles {
		if existing.ID == p.ID {
			storeData.Profiles[i] = p
			return s.store.WriteAll(storeData)
		}
	}

	storeData.Profiles = append(storeData.Profiles, p)
	return s.store.WriteAll(storeData)
}

// SaveGroup creates or updates a group. Validates unknown default keys
// and group tree integrity after the write.
func (s *ProfileService) SaveGroup(g ProfileGroup) error {
	if g.ID == "" {
		return ErrGroupIDRequired
	}

	// Validate group defaults if present.
	if g.Defaults != nil {
		if err := g.Defaults.Validate(); err != nil {
			return fmt.Errorf("%s: %w", g.ID, err)
		}
	}

	storeData, err := s.store.LoadAll()
	if err != nil {
		return fmt.Errorf("load store: %w", err)
	}

	for i, existing := range storeData.Groups {
		if existing.ID == g.ID {
			storeData.Groups[i] = g
			// Validate group tree after the change.
			if err := ValidateGroupTree(storeData.Groups); err != nil {
				return fmt.Errorf("group tree invalid after save: %w", err)
			}
			return s.store.WriteAll(storeData)
		}
	}

	storeData.Groups = append(storeData.Groups, g)
	if err := ValidateGroupTree(storeData.Groups); err != nil {
		return fmt.Errorf("group tree invalid after save: %w", err)
	}
	return s.store.WriteAll(storeData)
}

// ---------------------------------------------------------------------------
// Atomic import — build new document in memory, validate whole, write once
// ---------------------------------------------------------------------------

// AtomicImport merges profiles and groups into the store atomically. On any
// validation failure the store is unchanged. The import:
//
//  1. Loads current store state.
//  2. Merges profiles (overwrite on duplicate ID).
//  3. Merges groups (overwrite on duplicate ID, validates group tree).
//  4. Validates the full result.
//  5. Writes once.
func (s *ProfileService) AtomicImport(profiles []SSHProfile, groups []ProfileGroup) *ImportResult {
	result, err := s.applyImport(profiles, groups, nil, "")
	if err != nil {
		return &ImportResult{ImportErrors: []string{err.Error()}}
	}
	return result
}

var (
	// ErrImportPreviewStale means the collisions to which the user consented changed.
	ErrImportPreviewStale = errors.New("import collisions changed; preview again")
	// ErrImportPublicationUncertain applies only to the profiles document.
	ErrImportPublicationUncertain = errors.New("profile import publication is uncertain")
)

type ImportCollisions struct {
	Profiles map[string]bool
	Groups   map[string]bool
}

func importCollisions(data *storeData, profiles []SSHProfile, groups []ProfileGroup) ImportCollisions {
	wantedProfiles := make(map[string]bool, len(profiles))
	for _, p := range profiles {
		wantedProfiles[p.ID] = true
	}
	wantedGroups := make(map[string]bool, len(groups))
	for _, g := range groups {
		wantedGroups[g.ID] = true
	}
	found := ImportCollisions{Profiles: make(map[string]bool), Groups: make(map[string]bool)}
	for _, p := range data.Profiles {
		if wantedProfiles[p.ID] {
			found.Profiles[p.ID] = true
		}
	}
	for _, g := range data.Groups {
		if wantedGroups[g.ID] {
			found.Groups[g.ID] = true
		}
	}
	return found
}

func (c ImportCollisions) Matches(other ImportCollisions) bool {
	return maps.Equal(c.Profiles, other.Profiles) && maps.Equal(c.Groups, other.Groups)
}

// InspectImport derives the collisions and validates the merge from one snapshot.
func (s *ProfileService) InspectImport(profiles []SSHProfile, groups []ProfileGroup) (ImportCollisions, error) {
	data, err := s.store.LoadAll()
	if err != nil {
		return ImportCollisions{}, fmt.Errorf("load store: %w", err)
	}
	collisions := importCollisions(data, profiles, groups)
	return collisions, prepareImport(data, profiles, groups)
}

// ConfirmedImport checks the displayed collisions at the write boundary and
// publishes the credential batch ID in the same document as the profiles.
func (s *ProfileService) ConfirmedImport(profiles []SSHProfile, groups []ProfileGroup, expected ImportCollisions, batch string) (*ImportResult, error) {
	result, err := s.applyImport(profiles, groups, &expected, batch)
	if errors.Is(err, storage.ErrPublicationUncertain) {
		return nil, fmt.Errorf("%w: %w", ErrImportPublicationUncertain, err)
	}
	return result, err
}

func (s *ProfileService) applyImport(profiles []SSHProfile, groups []ProfileGroup, expected *ImportCollisions, batch string) (*ImportResult, error) {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	data, err := s.store.load()
	if err != nil {
		return nil, fmt.Errorf("load store: %w", err)
	}
	if expected != nil && !expected.Matches(importCollisions(data, profiles, groups)) {
		return nil, ErrImportPreviewStale
	}
	if err := prepareImport(data, profiles, groups); err != nil {
		return nil, err
	}
	if batch != "" {
		data.ImportBatch = batch
	}
	if err := s.store.writeLocked(data); err != nil {
		return nil, fmt.Errorf("write store: %w", err)
	}
	return &ImportResult{ProfilesImported: len(profiles), GroupsImported: len(groups)}, nil
}

func prepareImport(data *storeData, profiles []SSHProfile, groups []ProfileGroup) error {
	profileIDs := make(map[string]int, len(data.Profiles))
	for i, p := range data.Profiles {
		profileIDs[p.ID] = i
	}
	seenProfiles := make(map[string]bool, len(profiles))
	for _, p := range profiles {
		if p.ID == "" {
			return ErrProfileIDRequired
		}
		if seenProfiles[p.ID] {
			return fmt.Errorf("duplicate imported profile ID: %s", p.ID)
		}
		seenProfiles[p.ID] = true
		if p.Options.Host == "" {
			return fmt.Errorf("%s: host is required", p.ID)
		}
		if p.BehaviorOnSessionEnd != "" {
			v := p.BehaviorOnSessionEnd
			p.Options.BehaviorOnSessionEnd = &v
		} else {
			p.Options.BehaviorOnSessionEnd = nil
		}
		if i, exists := profileIDs[p.ID]; exists {
			data.Profiles[i] = p
		} else {
			data.Profiles = append(data.Profiles, p)
		}
	}
	groupIDs := make(map[string]int, len(data.Groups))
	for i, g := range data.Groups {
		groupIDs[g.ID] = i
	}
	seenGroups := make(map[string]bool, len(groups))
	for _, g := range groups {
		if g.ID == "" {
			return ErrGroupIDRequired
		}
		if seenGroups[g.ID] {
			return fmt.Errorf("duplicate imported group ID: %s", g.ID)
		}
		seenGroups[g.ID] = true
		if g.Defaults != nil {
			if err := g.Defaults.Validate(); err != nil {
				return fmt.Errorf("%s: %w", g.ID, err)
			}
		}
		if i, exists := groupIDs[g.ID]; exists {
			data.Groups[i] = g
		} else {
			data.Groups = append(data.Groups, g)
		}
	}
	if err := ValidateGroupTree(data.Groups); err != nil {
		return fmt.Errorf("group tree: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Snapshot + AtomicReplace — whole-store capture and restore
// ---------------------------------------------------------------------------

// ConfigSnapshot is the full profiles-and-groups state of the store,
// captured by Snapshot and written back by AtomicReplace.
type ConfigSnapshot struct {
	Profiles []SSHProfile
	Groups   []ProfileGroup
}

// Snapshot returns the store's entire current state. It is the read side of
// the export restore operation's rollback: the state captured here is what
// AtomicReplace writes back when an import fails after its commit point.
// The snapshot is a fresh read from the store; mutating it does not affect
// the store.
func (s *ProfileService) Snapshot() (ConfigSnapshot, error) {
	data, err := s.store.LoadAll()
	if err != nil {
		return ConfigSnapshot{}, fmt.Errorf("snapshot store: %w", err)
	}
	return ConfigSnapshot{
		Profiles: data.Profiles,
		Groups:   data.Groups,
	}, nil
}

// AtomicReplace validates the given state and, when valid, writes it as the
// ENTIRE store in one atomic write — the inverse of AtomicImport's merge.
// On any validation failure the store is unchanged.
//
// This is the rollback counterpart the export restore operation needs: a
// merged import cannot be undone with more merges, because a profile or
// group the import added survives every subsequent merge. Nothing outside
// the restore operation may call it.
func (s *ProfileService) AtomicReplace(snap ConfigSnapshot) error {
	d := &storeData{
		Profiles: make([]SSHProfile, len(snap.Profiles)),
		Groups:   make([]ProfileGroup, len(snap.Groups)),
	}
	copy(d.Profiles, snap.Profiles)
	copy(d.Groups, snap.Groups)

	for i := range d.Profiles {
		p := &d.Profiles[i]
		if p.ID == "" {
			return fmt.Errorf("profile with empty ID cannot be restored")
		}
		if p.Options.Host == "" {
			return fmt.Errorf("%s: host is required", p.ID)
		}
		// Sync BehaviorOnSessionEnd from Base to Options for storage,
		// exactly as SaveProfile and AtomicImport do.
		if p.BehaviorOnSessionEnd != "" {
			v := p.BehaviorOnSessionEnd
			p.Options.BehaviorOnSessionEnd = &v
		} else {
			p.Options.BehaviorOnSessionEnd = nil
		}
	}
	for _, g := range d.Groups {
		if g.ID == "" {
			return fmt.Errorf("group with empty ID cannot be restored")
		}
		if g.Defaults != nil {
			if err := g.Defaults.Validate(); err != nil {
				return fmt.Errorf("%s: %w", g.ID, err)
			}
		}
	}
	if err := ValidateGroupTree(d.Groups); err != nil {
		return fmt.Errorf("group tree invalid: %w", err)
	}
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	current, err := s.store.load()
	if err != nil {
		return err
	}
	d.ImportBatch = current.ImportBatch
	return s.store.writeLocked(d)
}
