// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package client

import "encoding/json"

// Nullable is a field of a partial update that is left out (the zero
// value), sent as JSON null to clear the stored value, or sent with a value.
// Tag it `omitzero`.
type Nullable[T any] struct {
	value *T
	set   bool
}

// Value sends v.
func Value[T any](v T) Nullable[T] { return Nullable[T]{value: &v, set: true} }

// Null sends a JSON null, which clears the value on servers that support it.
func Null[T any]() Nullable[T] { return Nullable[T]{set: true} }

// ValueOf sends *p, or leaves the field out when p is nil.
func ValueOf[T any](p *T) Nullable[T] {
	if p == nil {
		return Nullable[T]{}
	}
	return Value(*p)
}

// IsZero reports whether the field is left out.
func (n Nullable[T]) IsZero() bool { return !n.set }

// MarshalJSON writes the value, or null.
func (n Nullable[T]) MarshalJSON() ([]byte, error) {
	if n.value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*n.value)
}

// UnmarshalJSON reads a value or null; a field left out stays the zero value.
func (n *Nullable[T]) UnmarshalJSON(b []byte) error {
	n.set = true
	if string(b) == "null" {
		n.value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n.value = &v
	return nil
}

// Ptr is the value sent, nil when the field is null or left out.
func (n Nullable[T]) Ptr() *T { return n.value }

// IsNull reports whether the field is an explicit null.
func (n Nullable[T]) IsNull() bool { return n.set && n.value == nil }
