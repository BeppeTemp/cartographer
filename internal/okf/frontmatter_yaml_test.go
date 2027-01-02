package okf

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// AC-no-lost-data-15: a table of values, at least those listed in the diagnosis,
// alone and as list items, reads back as the same string from our parser and
// from yaml.v3; a date reads back the same from ours.
//
// The values are the ones the old serializer wrote unquoted and a YAML reader
// mis-read: block-scalar indicators, alias/directive/reserved/tag/anchor
// indicators, merge and complex-key words, control characters, and the words
// and numbers YAML resolves to null, boolean or number. Each must survive a
// write/read round-trip as the very same string.
func TestFrontmatterYAMLRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		val  string
	}{
		// Block-scalar indicators (read as empty by the old parser).
		{"block_pipe", "|"},
		{"block_gt", ">"},
		{"block_pipe_strip", "|-"},
		{"block_gt_plus", ">+"},
		// YAML indicators.
		{"alias", "*x*"},
		{"directive", "%x"},
		{"reserved_at", "@x"},
		{"backquote", "`x`"},
		{"tag", "!x"},
		{"complex_key", "? x"},
		{"anchor_space", "&a b"},
		{"merge_word", "="},
		{"merge_tag", "<<"},
		// Words YAML resolves to null or boolean.
		{"null_word", "null"},
		{"tilde", "~"},
		{"true_word", "true"},
		{"false_word", "false"},
		{"yes_word", "yes"},
		{"no_word", "no"},
		{"on_word", "on"},
		{"off_word", "off"},
		{"y_word", "y"},
		{"n_word", "n"},
		// Numbers YAML resolves to a number.
		{"int", "123"},
		{"float", "1.5"},
		{"hex", "0x1F"},
		{"octal", "0o17"},
		{"binary", "0b101"},
		{"underscore", "1_000"},
		// Numbers with underscores in a base prefix, a sign, or past int64:
		// YAML strips the underscores and reads the base before the sign.
		{"hex_underscore", "0x1_F"},
		{"binary_underscore", "0b1_0"},
		{"signed_hex", "+0x1F"},
		{"negative_hex", "-0x1F"},
		{"uint64_max_hex", "0xFFFFFFFFFFFFFFFF"},
		{"inf", ".inf"},
		{"nan", ".nan"},
		{"neg_inf", "-.inf"},
		{"pos_inf", "+.inf"},
		{"nan_mixed_case", ".NaN"},
		{"leading_zero_int", "00123"},
		{"float_trailing_zero", "1.0"},
		{"leading_zero", "01"},
		// A quoted full timestamp round-trips as a string through both readers.
		{"timestamp", "2024-01-01T00:00:00Z"},
		// Control characters (valid UTF-8).
		{"control_soh", "\x01"},
		{"control_nel", "\u0085"},
		// An interior NEL is a line break to a YAML reader, so it is quoted too:
		// the edge check in needsQuoting only catches it when it stands alone.
		{"control_nel_interior", "a\u0085b"},
		{"control_c1", "\u0080"},
		{"control_c1_end", "\u009F"},
		{"control_line_sep", "\u2028"},
		{"control_para_sep", "\u2029"},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/scalar", func(t *testing.T) {
			fm, _ := ParseFrontmatter("")
			fm.Set("key", tc.val)
			serialized := fm.Serialize()

			// Our parser.
			fm2, err := ParseFrontmatter(serialized)
			if err != nil {
				t.Fatalf("our parser failed on %q (serialized: %q): %v", tc.val, serialized, err)
			}
			got, ok := fm2.Get("key")
			if !ok {
				t.Fatalf("key not found after round-trip of %q", tc.val)
			}
			if s, ok := got.(string); !ok || s != tc.val {
				t.Errorf("scalar round-trip failed: wrote %q, read %q (%T)", tc.val, got, got)
			}

			// yaml.v3 reads the same file back as the same string.
			var m map[string]interface{}
			if err := yaml.Unmarshal([]byte(serialized), &m); err != nil {
				t.Fatalf("yaml.v3 failed on %q (serialized: %q): %v", tc.val, serialized, err)
			}
			gotY, ok := m["key"]
			if !ok {
				t.Fatalf("yaml.v3: key not found after round-trip of %q", tc.val)
			}
			if s, ok := gotY.(string); !ok || s != tc.val {
				t.Errorf("yaml.v3 scalar round-trip failed: wrote %q, read %q (%T)", tc.val, gotY, gotY)
			}
		})

		t.Run(tc.name+"/list", func(t *testing.T) {
			fm, _ := ParseFrontmatter("")
			fm.Set("list", []string{tc.val})
			serialized := fm.Serialize()

			// Our parser.
			fm2, err := ParseFrontmatter(serialized)
			if err != nil {
				t.Fatalf("our parser failed on list with %q (serialized: %q): %v", tc.val, serialized, err)
			}
			got, ok := fm2.Get("list")
			if !ok {
				t.Fatalf("list not found after round-trip with %q", tc.val)
			}
			list, ok := got.([]string)
			if !ok || len(list) != 1 || list[0] != tc.val {
				t.Fatalf("list item round-trip failed: wrote %q, read %q (%T)", tc.val, got, got)
			}

			// yaml.v3 reads the same file back as the same one-item list.
			var m map[string]interface{}
			if err := yaml.Unmarshal([]byte(serialized), &m); err != nil {
				t.Fatalf("yaml.v3 failed on list with %q (serialized: %q): %v", tc.val, serialized, err)
			}
			gotY, ok := m["list"]
			if !ok {
				t.Fatalf("yaml.v3: list not found after round-trip with %q", tc.val)
			}
			arr, ok := gotY.([]interface{})
			if !ok || len(arr) != 1 {
				t.Fatalf("yaml.v3 list is not a single-item list for %q: %T", tc.val, gotY)
			}
			if s, ok := arr[0].(string); !ok || s != tc.val {
				t.Errorf("yaml.v3 list item round-trip failed: wrote %q, read %q (%T)", tc.val, arr[0], arr[0])
			}
		})
	}

	// A date reads back the same from our parser. yaml.v3 resolves a bare date
	// to a time.Time, not a string, so a date is not part of the string table
	// above; it stays unquoted and our parser returns it verbatim.
	t.Run("date_roundtrip", func(t *testing.T) {
		date := "2024-01-15"
		fm, _ := ParseFrontmatter("")
		fm.Set("timestamp", date)
		serialized := fm.Serialize()

		fm2, err := ParseFrontmatter(serialized)
		if err != nil {
			t.Fatalf("our parser failed on date %q: %v", date, err)
		}
		got, _ := fm2.Get("timestamp")
		if got != date {
			t.Errorf("date round-trip failed: wrote %q, read %v", date, got)
		}
	})
}

// AC-no-lost-data-16: the content hash of a page holding priority: 3,
// flag: true, note: *x* and a list of numbers is the literal value computed
// before this change. CanonicalString renders with canonicalScalar (the old
// serializer), so widening Serialize's quoting does not move any hash.
func TestFrontmatterContentHashStable(t *testing.T) {
	raw := "---\npriority: 3\nflag: true\nnote: *x*\nnumbers: [1, 2, 3]\n---\n# Test\n\nBody text.\n"

	// The literal content hash computed before this change.
	const wantHash = "145a554871043ad584e9de788c8274716e833863140a4184b46da5be25b5c7d4"
	if got := ContentHash(raw); got != wantHash {
		t.Errorf("content hash changed: got %s, want %s", got, wantHash)
	}

	// The canonical form the hash is computed from keeps the old rendering:
	// *x* unquoted, the numbers unquoted.
	fm, err := ParseFrontmatter("priority: 3\nflag: true\nnote: *x*\nnumbers: [1, 2, 3]")
	if err != nil {
		t.Fatal(err)
	}
	if want := "flag: true\nnote: *x*\nnumbers: [1, 2, 3]\npriority: 3"; fm.CanonicalString() != want {
		t.Errorf("CanonicalString changed:\n got %q\nwant %q", fm.CanonicalString(), want)
	}

	// Serialize, which writes the file, now quotes *x* (the fix) even though
	// the hash above is unchanged.
	if s := fm.Serialize(); !strings.Contains(s, "note: \"*x*\"") {
		t.Errorf("Serialize did not quote *x*: %s", s)
	}
}

// Test that a value that was written unquoted as a number stays unquoted
// after a Set changes it.
func TestFrontmatterUnquotedNumberStaysUnquoted(t *testing.T) {
	raw := "priority: 3\ntitle: test"
	fm, err := ParseFrontmatter(raw)
	if err != nil {
		t.Fatal(err)
	}

	// Change the priority to another number.
	fm.Set("priority", "4")
	serialized := fm.Serialize()

	// The value should stay unquoted because the page originally wrote it unquoted.
	if !strings.Contains(serialized, "priority: 4") {
		t.Errorf("priority was not kept unquoted: %s", serialized)
	}
	if strings.Contains(serialized, "priority: \"4\"") {
		t.Errorf("priority was quoted when it should stay unquoted: %s", serialized)
	}
}

// Test that a value written in quotes stays quoted.
func TestFrontmatterQuotedValueStaysQuoted(t *testing.T) {
	raw := "version: \"1.0\"\ntitle: test"
	fm, err := ParseFrontmatter(raw)
	if err != nil {
		t.Fatal(err)
	}

	// Change the version.
	fm.Set("version", "2.0")
	serialized := fm.Serialize()

	// The new value should be quoted because it looks like a number.
	if !strings.Contains(serialized, "version: \"2.0\"") {
		t.Errorf("version was not quoted: %s", serialized)
	}
}

// The C1 control characters (U+0080-U+009F but U+0085, a line break the loop
// covers) are not printable in YAML 1.1: a value holding one is written quoted,
// whatever a plain scalar would otherwise do with it.
func TestFrontmatterC1ControlIsQuoted(t *testing.T) {
	fm, err := ParseFrontmatter("")
	if err != nil {
		t.Fatal(err)
	}
	fm.Set("key", "a\u0080b")
	serialized := fm.Serialize()
	if !strings.Contains(serialized, `key: "a\u0080b"`) {
		t.Errorf("the C1 control character went out bare: %q", serialized)
	}
}
