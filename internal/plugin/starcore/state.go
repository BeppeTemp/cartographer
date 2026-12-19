package starcore

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// StateStore is a server script's ephemeral key/value store (D2893):
// one per plugin and KB, in the host's memory, each key with an expiry. Values
// are JSON texts; the host bounds keys, sizes and TTL.
type StateStore interface {
	Get(key string) (string, bool)
	Set(key, value string, ttl time.Duration) error
	Delete(key string) bool
	Keys(prefix string) []string
}

// StateHolder is what a call's Ext implements for the state module.
type StateHolder interface {
	State() StateStore
}

// State limits the module enforces before the host sees a value.
const (
	StateDefaultTTL = time.Hour
	StateMaxTTL     = 24 * time.Hour
	StateMaxKey     = 256
	StateMaxValue   = 64 << 10
)

var stateDecode = boundedDecode(json.Module.Members["decode"])

// StateModule is the state module: get, set, delete, keys.
func StateModule() *starlarkstruct.Module {
	return &starlarkstruct.Module{Name: "state", Members: starlark.StringDict{
		"get":    starlark.NewBuiltin("state.get", stateGet),
		"set":    starlark.NewBuiltin("state.set", stateSet),
		"delete": starlark.NewBuiltin("state.delete", stateDelete),
		"keys":   starlark.NewBuiltin("state.keys", stateKeys),
	}}
}

func stateOf(thread *starlark.Thread, fn string) (StateStore, *CallCtx, error) {
	c, err := CallPhase(thread, fn)
	if err != nil {
		return nil, nil, err
	}
	h, ok := c.Ext.(StateHolder)
	if !ok || h.State() == nil {
		return nil, nil, errors.New(fn + ": no state store is reachable from here (it exists only in a server call on a KB)")
	}
	return h.State(), c, nil
}

func checkStateKey(fn, key string) error {
	if key == "" || len(key) > StateMaxKey {
		return fmt.Errorf("%s: the key must be 1 to %d bytes", fn, StateMaxKey)
	}
	return nil
}

// stateGet is state.get(key, default=None): the value stored under key, a
// fresh copy, or default when it is missing or expired.
func stateGet(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var key string
	var def starlark.Value = starlark.None
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "key", &key, "default?", &def); err != nil {
		return nil, err
	}
	st, _, err := stateOf(thread, b.Name())
	if err != nil {
		return nil, err
	}
	if err := checkStateKey(b.Name(), key); err != nil {
		return nil, err
	}
	text, ok := st.Get(key)
	if !ok {
		return def, nil
	}
	return starlark.Call(thread, stateDecode, starlark.Tuple{starlark.String(text)}, nil)
}

// stateSet is state.set(key, value, ttl_seconds=3600): stores a JSON-able value.
func stateSet(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var key string
	var v starlark.Value
	ttlSeconds := int(StateDefaultTTL / time.Second)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "key", &key, "value", &v, "ttl_seconds?", &ttlSeconds); err != nil {
		return nil, err
	}
	st, c, err := stateOf(thread, b.Name())
	if err != nil {
		return nil, err
	}
	if err := checkStateKey(b.Name(), key); err != nil {
		return nil, err
	}
	if ttlSeconds < 1 || ttlSeconds > int(StateMaxTTL/time.Second) {
		return nil, fmt.Errorf("%s: ttl_seconds must be 1 to %d", b.Name(), int(StateMaxTTL/time.Second))
	}
	var buf bytes.Buffer
	if err := EncodeJSON(c.Ctx, &buf, v, 0); err != nil {
		return nil, err
	}
	if buf.Len() > StateMaxValue {
		return nil, &CallError{Kind: LimitExceeded, Msg: fmt.Sprintf("%s: the value is %d bytes as JSON, over the %d byte cap", b.Name(), buf.Len(), StateMaxValue)}
	}
	if err := st.Set(key, buf.String(), time.Duration(ttlSeconds)*time.Second); err != nil {
		return nil, &CallError{Kind: LimitExceeded, Msg: b.Name() + ": " + err.Error()}
	}
	return starlark.None, nil
}

// stateDelete is state.delete(key): True when a live value was removed.
func stateDelete(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var key string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "key", &key); err != nil {
		return nil, err
	}
	st, _, err := stateOf(thread, b.Name())
	if err != nil {
		return nil, err
	}
	if err := checkStateKey(b.Name(), key); err != nil {
		return nil, err
	}
	return starlark.Bool(st.Delete(key)), nil
}

// stateKeys is state.keys(prefix=""): the live keys, sorted.
func stateKeys(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	prefix := ""
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "prefix?", &prefix); err != nil {
		return nil, err
	}
	st, _, err := stateOf(thread, b.Name())
	if err != nil {
		return nil, err
	}
	keys := st.Keys(prefix)
	out := make([]starlark.Value, len(keys))
	for i, k := range keys {
		out[i] = starlark.String(k)
	}
	return starlark.NewList(out), nil
}
