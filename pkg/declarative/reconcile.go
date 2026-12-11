// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package declarative

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrKindNotRegistered is returned for an object whose kind the registry does
// not have.
var ErrKindNotRegistered = errors.New("kind is not registered")

// ErrInvalidDocument is returned by ParseObject when the document is not
// exactly one manifest.
var ErrInvalidDocument = errors.New("expected exactly one manifest document")

// Reconciler reconciles single objects against a server: the per-resource
// counterpart of Prepare/Execute, for controllers that own one object at a
// time and keep their own bookkeeping (it writes no ownership markers and
// never prunes). It runs the same schema, diff and write code as `oa apply`,
// so a change is detected and applied exactly the way `oa diff`/`oa apply` do.
//
// A Reconciler is stateless and safe for concurrent use as long as API is.
// Every call reads the live state afresh; nothing is cached between calls.
type Reconciler struct {
	Registry *Registry
	API      API
	// Resolver turns the SecretRefs of an object into values; the zero value
	// reads the process environment and the file system. A caller that holds
	// secrets elsewhere sets LookupEnv to serve them.
	Resolver SecretResolver
}

// NewReconciler returns a Reconciler for the kinds in reg talking to api.
func NewReconciler(reg *Registry, api API) *Reconciler {
	return &Reconciler{Registry: reg, API: api}
}

// Observation is the state of one desired object on the server.
type Observation struct {
	// Exists reports whether an object with the key of the desired object is on
	// the server.
	Exists bool
	// UpToDate reports whether Exists and nothing differs.
	UpToDate bool
	// Live is the server object; nil unless Exists.
	Live *Live
	// Changes are the field-level differences; for an object that does not
	// exist, every desired field as an addition. Secret changes carry no value
	// until Update resolves them.
	Changes []Change
}

// ParseObject loads and validates the single manifest document doc (the
// `oa apply` format: apiVersion, kind, metadata, spec) into an Object. Secret
// fields take {secretRef: {env: NAME}} like in a manifest file; relative
// `file` references resolve against the working directory.
func ParseObject(reg *Registry, doc []byte) (*Object, error) {
	objs, errs := parseDocuments(reg, manifestFile{display: "<object>", stdin: true}, doc)
	if len(errs) > 0 {
		return nil, ValidationErrors(errs)
	}

	if len(objs) != 1 {
		return nil, fmt.Errorf("%w, got %d", ErrInvalidDocument, len(objs))
	}

	return objs[0], nil
}

// Key returns the natural key of o in its kind.
func (r *Reconciler) Key(o *Object) (string, error) {
	k, err := r.kind(o.Kind)
	if err != nil {
		return "", err
	}

	return k.Key(o), nil
}

func (r *Reconciler) kind(name string) (Kind, error) {
	k, ok := r.Registry.Get(name)
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrKindNotRegistered, name)
	}

	return k, nil
}

// kindOf resolves the kind of o and runs the kind's cross-field validation.
func (r *Reconciler) kindOf(o *Object) (Kind, error) {
	k, err := r.kind(o.Kind)
	if err != nil {
		return nil, err
	}

	if v, ok := k.(Validator); ok {
		if errs := v.Validate(o); len(errs) > 0 {
			return nil, ValidationErrors(errs)
		}
	}

	return k, nil
}

// Observe reads the server object matching o and diffs o against it.
//
// An ambiguous name (several objects) is an error wrapping ErrAmbiguous. A
// change to an immutable field returns the observation together with an error
// wrapping ErrImmutable: applying it would fail on the server.
func (r *Reconciler) Observe(ctx context.Context, o *Object) (*Observation, error) {
	k, err := r.kindOf(o)
	if err != nil {
		return nil, err
	}

	key := k.Key(o)

	live, err := r.fetch(ctx, k, key)
	if err != nil {
		return nil, err
	}

	if live == nil {
		return &Observation{Changes: createChanges(o)}, nil
	}

	live.Kind = k.Name()

	res := diffSpec(k.Schema(), o.Spec, live.Spec, live.Secrets, false)
	obs := &Observation{Exists: true, UpToDate: len(res.Changes) == 0, Live: live, Changes: res.Changes}

	if len(res.Immutable) > 0 {
		return obs, fmt.Errorf("%w %s cannot be changed on an existing object; delete the object and create it again",
			ErrImmutable, strings.Join(res.Immutable, ", "))
	}

	return obs, nil
}

// fetch returns the one live object with key, nil when there is none. A kind
// that implements Getter reads only that object, any other lists its kind.
func (r *Reconciler) fetch(ctx context.Context, k Kind, key string) (*Live, error) {
	env := NewEnv(r.API)

	if g, ok := k.(Getter); ok {
		live, found, err := g.Get(ctx, env, key)
		if err != nil {
			return nil, fmt.Errorf("read %s %q from the server: %w", k.Name(), key, err)
		}

		if !found {
			return nil, nil //nolint:nilnil // nil = absent
		}

		return live, nil
	}

	list, err := k.List(ctx, env)
	if err != nil {
		return nil, fmt.Errorf("read %s state from the server: %w", k.Name(), err)
	}

	var found []*Live

	for _, l := range list {
		if l.Key == key {
			found = append(found, l)
		}
	}

	switch len(found) {
	case 0:
		return nil, nil //nolint:nilnil // nil = absent
	case 1:
		return found[0], nil
	}

	return nil, fmt.Errorf("%s: %w: %d objects on the server share this name", Ident(k.Name(), key), ErrAmbiguous, len(found))
}

// Create creates o and returns its server-side id. A kind with follow-up steps
// (a repository's quota, policies and rules) may fail after the object exists;
// the id is then returned together with the error, and the next Observe finds
// the object and Update completes it.
func (r *Reconciler) Create(ctx context.Context, o *Object) (string, error) {
	k, err := r.kindOf(o)
	if err != nil {
		return "", err
	}

	obj, err := r.Resolver.resolveObject(o)
	if err != nil {
		return "", err
	}

	id, err := k.Create(ctx, NewEnv(r.API), obj)
	if err != nil {
		return id, fmt.Errorf("create %s: %w", Ident(o.Kind, k.Key(o)), err)
	}

	return id, nil
}

// Update applies the changes of obs, as returned by Observe for o, and returns
// the server-side id. Only the changed fields are sent. An up-to-date
// observation sends nothing.
func (r *Reconciler) Update(ctx context.Context, obs *Observation, o *Object) (string, error) {
	k, err := r.kindOf(o)
	if err != nil {
		return "", err
	}

	if obs == nil || obs.Live == nil {
		return "", fmt.Errorf("update %s: %w", Ident(o.Kind, k.Key(o)), errNotObserved)
	}

	if len(obs.Changes) == 0 {
		return obs.Live.ID, nil
	}

	ident := Ident(o.Kind, k.Key(o))

	changes, err := r.Resolver.resolveChanges(ident, obs.Changes)
	if err != nil {
		return obs.Live.ID, err
	}

	id, err := k.Update(ctx, NewEnv(r.API), obs.Live, o, changes)
	if id == "" {
		id = obs.Live.ID
	}

	if err != nil {
		return id, fmt.Errorf("update %s: %w", ident, err)
	}

	return id, nil
}

var errNotObserved = errors.New("the object does not exist on the server (observe it first)")

// Delete removes the observed object from the server.
func (r *Reconciler) Delete(ctx context.Context, obs *Observation) error {
	if obs == nil || obs.Live == nil {
		return nil
	}

	k, err := r.kind(obs.Live.Kind)
	if err != nil {
		return err
	}

	if err := k.Delete(ctx, NewEnv(r.API), obs.Live); err != nil {
		return fmt.Errorf("delete %s: %w", Ident(obs.Live.Kind, obs.Live.Key), err)
	}

	return nil
}
