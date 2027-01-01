package community_test

import (
	"testing"

	"fox-dayi-bot/internal/community"
)

func TestDMPartKindCanonicalFormatAndParse(t *testing.T) {
	for _, tc := range []struct {
		part int
		kind string
		ok   bool
	}{
		{0, "", false},
		{-1, "", false},
		{1, "dm", true},
		{2, "dm_0002", true},
		{10, "dm_0010", true},
		{9999, "dm_9999", true},
		{10000, "dm_10000", true},
	} {
		kind, ok := community.DMPartKind(tc.part)
		if kind != tc.kind || ok != tc.ok {
			t.Fatal(tc.part, kind, ok)
		}
		if ok {
			part, parsed := community.DMPart(kind)
			if !parsed || part != tc.part {
				t.Fatal(kind, part, parsed)
			}
		}
	}
	for _, kind := range []string{
		"", "dm_", "dm_1", "dm_01", "dm_0000", "dm_0001", "dm_00002",
		"dm_2", "dm_-002", "dm_0002x", "DM", "dm_0002 ", "dm_999999999999999999999999",
		"public", "receipt_active",
	} {
		if part, ok := community.DMPart(kind); ok || part != 0 {
			t.Fatal("accepted non-canonical kind", kind, part, ok)
		}
	}
}
