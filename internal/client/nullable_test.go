// SPDX-FileCopyrightText: 2024-2026 Temps Contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package client

import (
	"encoding/json"
	"testing"
)

func TestNullable(t *testing.T) {
	type body struct {
		A Nullable[string] `json:"a,omitzero"`
		B Nullable[int64]  `json:"b,omitzero"`
		C Nullable[string] `json:"c,omitzero"`
	}
	got, err := json.Marshal(body{A: Value("x"), B: Null[int64]()})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"a":"x","b":null}` {
		t.Fatalf("got %s", got)
	}
	if got, _ := json.Marshal(body{C: ValueOf[string](nil)}); string(got) != `{}` {
		t.Fatalf("ValueOf(nil) sent %s", got)
	}
	var back body
	if err := json.Unmarshal([]byte(`{"a":"y","b":null}`), &back); err != nil {
		t.Fatal(err)
	}
	if *back.A.Ptr() != "y" || !back.B.IsNull() || !back.C.IsZero() {
		t.Fatalf("decoded %+v", back)
	}
}
