package lint

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

func writePersonalSource(t *testing.T, k *kb.KB, locator, status string) {
	t.Helper()
	writeFile(t, k.DataRoot(), "sources/_map.md", "---\ntype: Map\nkind: map\ntitle: Sources\n---\n")
	front := "---\ntype: Source\ntitle: S\nlocator: \"" + locator + "\"\n"
	if status != "" {
		front += "status: " + status + "\n"
	}
	writeFile(t, k.DataRoot(), "sources/s.md", front+"---\nA source.\n")
}

func locatorItems(t *testing.T, k *kb.KB) []ReviewItem {
	t.Helper()
	var out []ReviewItem
	for _, it := range itemsOf(review(t, k), ReviewObservation) {
		if it.Check == "locator_personal" {
			out = append(out, it)
		}
	}
	return out
}

var personalLocators = map[string]string{
	// AC-personal-sources-1
	"https://example-my.sharepoint.com/personal/user_example_com/Documents/a.docx": "personal OneDrive folder",
	"https://EXAMPLE-MY.SharePoint.com:443/Personal/user_example_com/a.docx":       "personal OneDrive folder",
	"https://example-my.sharepoint.com/:f:/g/personal/user_example_com/abc?e=1":    "personal OneDrive folder",
	"https://onedrive.live.com/?id=x":                                              "personal OneDrive",
	"http://OneDrive.Live.com":                                                     "personal OneDrive",
	"https://outlook.office.com/mail/inbox/id/AAA":                                 "web mail message",
	"https://outlook.office365.com/Mail/inbox/id/AAA":                              "web mail message",
	"https://outlook.live.com:443/mail/0/inbox/id/AAA":                             "web mail message",
	"https://mail.google.com/mail/u/0/#inbox/abc":                                  "web mail message",
	"https://mail.google.com/mail/u/0#<message%zz@example.com>":                    "web mail message",
	"mailto:user@example.com":                                                      "mailbox address",
	"MAILTO:user@example.com":                                                      "mailbox address",
	"https://drive.google.com/drive/my-drive":                                      "personal Google Drive",
	"https://drive.google.com/drive/u/0/My-Drive/reports":                          "personal Google Drive",
}

// AC-personal-sources-2: the shapes left out on purpose. Adding a host to the
// list has to change this table too.
var otherLocators = []string{
	"https://drive.google.com/file/d/abc",
	"https://drive.google.com/drive/folders/abc",
	"https://docs.google.com/document/d/abc",
	"https://1drv.ms/x",
	"https://example.sharepoint.com/sites/team",
	"https://example.sharepoint.com/personal/user_example_com",
	"https://example-my.sharepoint.com/sites/team",
	"https://www.dropbox.com/scl/fi/x",
	"https://app.box.com/file/1",
	"https://www.icloud.com/iclouddrive/abc",
	"https://teams.microsoft.com/l/message/abc",
	"https://example.com/mail/",
	"https://example.com/docs/a",
	"https://outlook.office.com/calendar/view",
	"ftp://mail.google.com/mail/",
	"file:///x",
	"{{path:docs}}/a.docx",
	"{{repo:docs}}/a.docx",
	"https://onedrive.live.com/{{path:docs}}",
	"mailto:{{path:docs}}",
	"",
	"   ",
}

func TestPersonalLocatorShapes(t *testing.T) {
	t.Parallel()
	for locator, want := range personalLocators {
		if got := personalLocatorKind(locator); got != want {
			t.Errorf("%q: kind %q, want %q", locator, got, want)
		}
	}
	for _, locator := range otherLocators {
		if got := personalLocatorKind(locator); got != "" {
			t.Errorf("%q: kind %q, want none", locator, got)
		}
	}
}

// AC-personal-sources-1, AC-personal-sources-3: one observation naming the
// Source, whose text holds nothing of the locator.
func TestLocatorPersonalItem(t *testing.T) {
	t.Parallel()
	for locator, kind := range personalLocators {
		k := tempKB(t)
		writePersonalSource(t, k, locator, "")
		items := locatorItems(t, k)
		if len(items) != 1 || len(items[0].Concepts) != 1 || items[0].Concepts[0] != "sources/s" {
			t.Fatalf("%q: items = %+v", locator, items)
		}
		text := strings.ToLower(items[0].Evidence + " " + items[0].SuggestedAction)
		if !strings.Contains(items[0].Evidence, kind) {
			t.Errorf("%q: evidence does not name %q: %s", locator, kind, items[0].Evidence)
		}
		for _, secret := range []string{"example", "user_", "http", "mailto", "sharepoint", ".com", "inbox", "aaa"} {
			if strings.Contains(text, secret) {
				t.Errorf("%q: the item holds %q: %s", locator, secret, text)
			}
		}
		// A caller who cannot see the Source does not receive its item.
		if got := FilterReview(items, func(string) bool { return false }, false); len(got) != 0 {
			t.Errorf("%q: hidden Source listed: %+v", locator, got)
		}
		if got := FilterReview(items, func(string) bool { return true }, false); len(got) != 1 {
			t.Errorf("%q: a caller who sees the Source lost the item", locator)
		}
	}
}

// AC-personal-sources-2: no item for a shape left out, a locator that is not a
// string, a missing one, or a page that is not a Source.
func TestLocatorPersonalQuiet(t *testing.T) {
	t.Parallel()
	k := tempKB(t)
	for _, locator := range otherLocators {
		writePersonalSource(t, k, locator, "")
		if items := locatorItems(t, k); len(items) != 0 {
			t.Errorf("%q: items = %+v", locator, items)
		}
	}
	for name, front := range map[string]string{
		"no locator":   "type: Source\ntitle: S\n",
		"list locator": "type: Source\ntitle: S\nlocator: [\"mailto:user@example.com\"]\n",
		"not a Source": "type: Note\ntitle: S\nlocator: \"mailto:user@example.com\"\n",
	} {
		writeFile(t, k.DataRoot(), "sources/s.md", "---\n"+front+"---\nSee mailto:user@example.com\n")
		if items := locatorItems(t, k); len(items) != 0 {
			t.Errorf("%s: items = %+v", name, items)
		}
	}
}

// AC-personal-sources-4: retiring the Source closes the item (the patched
// locator is the closer of TestObservationsCloseOnPageState); another field
// does not.
func TestLocatorPersonalRetired(t *testing.T) {
	t.Parallel()
	const locator = "mailto:user@example.com"
	k := tempKB(t)
	for status, want := range map[string]int{"archived": 0, "deprecated": 0, "superseded": 0, "active": 1} {
		writePersonalSource(t, k, locator, status)
		if items := locatorItems(t, k); len(items) != want {
			t.Errorf("status %s: items = %+v, want %d", status, items, want)
		}
	}
	writeFile(t, k.DataRoot(), "sources/s.md", "---\ntype: Source\ntitle: S\nlocator: \""+locator+"\"\nlocator_checked: true\n---\nKept on purpose.\n")
	if items := locatorItems(t, k); len(items) != 1 {
		t.Errorf("a note on the page closed the item: %+v", items)
	}
}
