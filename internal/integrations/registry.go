package integrations

import "sync"

const UnregisteredDetail = "integration is not registered yet"

type Module interface {
	ID() ID
	Apply() ApplyResult
	Status() Status
	Rollback() ApplyResult
}

// ForcedModule is implemented by modules whose user-owned conflicts can be
// taken over after an explicit confirmation: fail-closed by default, the
// displaced bytes are journaled and restored by rollback.
type ForcedModule interface {
	Module
	ApplyForced() ApplyResult
}

type ForcedRollbackModule interface {
	Module
	RollbackForced() ApplyResult
}

type Registry struct {
	mu      sync.Mutex
	modules map[ID]Module
	enabled func() map[ID]bool
	refused map[ID]Refusal
}

func NewRegistry() *Registry {
	return &Registry{modules: make(map[ID]Module), refused: make(map[ID]Refusal)}
}

func (r *Registry) SetEnabledSource(src func() map[ID]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.enabled = src
}

func (r *Registry) Register(module Module) error {
	if _, exists := r.modules[module.ID()]; exists {
		return &duplicateIntegrationError{id: module.ID()}
	}
	r.modules[module.ID()] = module
	return nil
}

type duplicateIntegrationError struct{ id ID }

func (e *duplicateIntegrationError) Error() string {
	return "prism: integration " + string(e.id) + " is already registered"
}

func (r *Registry) unregistered(id ID) ApplyResult {
	return ApplyResult{OK: false, ID: id, Reason: UnregisteredDetail}
}

// Apply serializes mutations across modules: overlapping apply/rollback calls
// for the same client take the registry lock for the whole staged write, so
// the sibling stage file never has two writers.
func (r *Registry) Apply(id ID) ApplyResult {
	return r.ApplyForced(id, false)
}

func (r *Registry) ApplyForced(id ID, force bool) ApplyResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	module, ok := r.modules[id]
	if !ok {
		return r.unregistered(id)
	}
	apply := module.Apply
	if force {
		if forced, ok := module.(ForcedModule); ok {
			apply = forced.ApplyForced
		}
	}
	result := apply()
	if result.OK {
		delete(r.refused, id)
	}
	return result
}

func (r *Registry) Rollback(id ID) ApplyResult {
	return r.RollbackForced(id, false)
}

func (r *Registry) RollbackForced(id ID, force bool) ApplyResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	module, ok := r.modules[id]
	if !ok {
		return r.unregistered(id)
	}
	if force {
		if forced, ok := module.(ForcedRollbackModule); ok {
			return forced.RollbackForced()
		}
	}
	return module.Rollback()
}

// ApplyEnabled applies every enabled registered module under the registry
// mutex, mirroring Apply's serialization: overlapping callers never race a
// staged write. Returns only the non-OK results.
func (r *Registry) ApplyEnabled() []ApplyResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.enabled == nil {
		return nil
	}
	enabled := r.enabled()
	var refused []ApplyResult
	for _, id := range IDs {
		if !enabled[id] {
			continue
		}
		if result, ok := r.autoApplyLocked(id); ok && !result.OK {
			refused = append(refused, result)
		}
	}
	return refused
}

// AutoApply runs the automatic apply of one client that was just enabled, so
// the next status already carries its outcome. A client that was turned off
// again in the meantime stays untouched.
func (r *Registry) AutoApply(id ID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.enabled == nil || !r.enabled()[id] {
		return
	}
	r.autoApplyLocked(id)
}

// autoApplyLocked never forces: a blocked or conflicted config is reported
// by its own status and stays untouched. It reports false for an
// unregistered client.
func (r *Registry) autoApplyLocked(id ID) (ApplyResult, bool) {
	module, ok := r.modules[id]
	if !ok {
		return ApplyResult{}, false
	}
	delete(r.refused, id)
	status := module.Status()
	if status.Blocked || status.Conflict != "" {
		return ApplyResult{ID: id, Reason: status.Detail, Retryable: status.Conflict == ConflictJournal, Conflict: status.Conflict}, true
	}
	result := module.Apply()
	if !result.OK {
		refusal := Refusal{Reason: result.Reason, Code: result.Code}
		if result.Retryable && result.Conflict == "" {
			refusal.Reason += " Apply it by hand to choose whether Prism replaces it."
		}
		r.refused[id] = refusal
	}
	return result, true
}

func (r *Registry) Status() []Status {
	out := make([]Status, 0, len(IDs))
	for _, id := range IDs {
		out = append(out, r.StatusOf(id))
	}
	return out
}

func (r *Registry) StatusOf(id ID) Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	module, ok := r.modules[id]
	if !ok {
		return Status{ID: id, Installed: false, Managed: false, Enabled: false, TargetPath: nil, Endpoint: nil, Drift: false, Detail: UnregisteredDetail}
	}
	st := module.Status()
	if r.enabled != nil && r.enabled()[id] {
		st.Enabled = true
		if refusal, ok := r.refused[id]; ok {
			st.LastRefusal = &refusal
		}
	}
	return st
}
