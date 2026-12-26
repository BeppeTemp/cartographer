package clientconfig

import (
	"maps"
	"slices"
	"testing"
)

// AC-client-multi-server-4
func TestKBNames_QualifiesOnlyCollisions(t *testing.T) {
	names, qualified := KBNames(map[string][]string{
		"s2": {"shared", "only-b"},
		"s1": {"only-a", "shared"},
	}, nil)
	if want := []string{"only-a", "s1/shared", "s2/shared", "only-b"}; !slices.Equal(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}
	if want := map[string]string{"s1/shared": "s1", "s2/shared": "s2"}; !maps.Equal(qualified, want) {
		t.Errorf("qualified = %v, want %v", qualified, want)
	}

	// One server keeps its order, and a name it lists twice is no collision.
	names, qualified = KBNames(map[string][]string{"s1": {"b", "a", "b"}}, nil)
	if !slices.Equal(names, []string{"b", "a"}) || len(qualified) != 0 {
		t.Errorf("one server: names = %v, qualified = %v", names, qualified)
	}
}

// An ancestor qualifies a listed name and is not a name of its own.
func TestKBNames_AncestorsCountForNamingOnly(t *testing.T) {
	names, qualified := KBNames(map[string][]string{"s2": {"company"}}, map[string][]string{"s1": {"company", "base"}})
	if !slices.Equal(names, []string{"s2/company"}) || qualified["s2/company"] != "s2" || len(qualified) != 1 {
		t.Errorf("names = %q, qualified = %v", names, qualified)
	}
}

// AC-client-multi-server-4
func TestResolve_Ambiguous(t *testing.T) {
	cfg := &Config{ServerName: "s1", Servers: []Server{{Name: "s1"}, {Name: "s2"}, {Name: "s3"}}}
	per := map[string][]string{"s1": {"shared", "all", "only-a"}, "s2": {"shared", "all"}, "s3": {"all"}}

	for name, want := range map[string]string{
		"shared": `KB "shared" is served by s1 and s2: use s1/shared or s2/shared`,
		"all":    `KB "all" is served by s1, s2 and s3: use s1/all, s2/all or s3/all`,
	} {
		if _, _, err := cfg.Resolve(name, per); err == nil || err.Error() != want {
			t.Errorf("Resolve(%q) error = %v, want %s", name, err, want)
		}
	}
	for _, tc := range []struct{ name, server, kb string }{
		{"only-a", "s1", "only-a"},
		{"s2/shared", "s2", "shared"},
		{"s3/gone", "s3", "gone"},
		{"gone", "", "gone"},
		{"other/shared", "", "other/shared"},
	} {
		server, kb, err := cfg.Resolve(tc.name, per)
		if err != nil || server != tc.server || kb != tc.kb {
			t.Errorf("Resolve(%q) = %q, %q, %v; want %q, %q", tc.name, server, kb, err, tc.server, tc.kb)
		}
	}
}
