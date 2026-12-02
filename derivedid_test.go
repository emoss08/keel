package keel_test

import (
	"strings"
	"testing"
	"time"

	"github.com/emoss08/keel"
)

func TestDerivedID(t *testing.T) {
	cases := []struct{ prefix, key, want string }{
		{"usr_", "users/devadmin", "usr_0000000000RXEF7K3CQCTH6759"},
		{"", "users/devadmin", "0000000000RXEF7K3CQCTH6759"},
		{"usr_", "", "usr_0000000000WERC8GMRZGE196QV"},
		{"org_", "organizations/trenova-logistics@x", "org_0000000000WPPABST4W5X9HXHX"},
	}
	for _, c := range cases {
		if got := keel.DerivedID(c.prefix, c.key); got != c.want {
			t.Errorf("DerivedID(%q, %q) = %q, want %q", c.prefix, c.key, got, c.want)
		}
	}
}

func TestDerivedIDShape(t *testing.T) {
	a, b := keel.DerivedID("x_", "a"), keel.DerivedID("x_", "b")
	if a == b {
		t.Fatalf("different keys derived the same ID %q", a)
	}
	for _, id := range []string{a, b} {
		body := strings.TrimPrefix(id, "x_")
		if len(body) != 26 || !strings.HasPrefix(body, "0000000000") {
			t.Errorf("%q is not a ULID at time zero", id)
		}
		if strings.ContainsAny(body, "ILOU") {
			t.Errorf("%q has a letter Crockford base32 excludes", id)
		}
	}
}

func TestNewULID(t *testing.T) {
	before := time.Now().UnixMilli()
	a, b := keel.NewULID("evt_"), keel.NewULID("evt_")
	after := time.Now().UnixMilli()
	if a == b {
		t.Fatalf("two calls returned %q", a)
	}
	for _, id := range []string{a, b} {
		body, ok := strings.CutPrefix(id, "evt_")
		if !ok || len(body) != 26 || strings.ContainsAny(body, "ILOU") {
			t.Fatalf("%q is not evt_ and a ULID", id)
		}
		var ms int64
		for _, c := range body[:10] {
			ms = ms<<5 | int64(strings.IndexRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", c))
		}
		if ms < before || ms > after {
			t.Errorf("%q has time %d, want between %d and %d", id, ms, before, after)
		}
	}
}

func BenchmarkDerivedID(b *testing.B) {
	for b.Loop() {
		_ = keel.DerivedID("usr_", "users/devadmin")
	}
}
