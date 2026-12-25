package lint

import (
	"net/url"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// personalLocatorShape is one public URL shape that points into one person's
// mailbox or drive. Both functions receive lowercased input.
type personalLocatorShape struct {
	host func(host string) bool
	path func(path string) bool
	kind string
}

// personalLocatorShapes is a fixed list, not a setting: a list a KB could
// change is a check a KB could switch off (D907). It holds only shapes where
// the URL alone tells a person's place from a shared one. A Drive or Docs file
// or folder id, a short or shared link, a SharePoint team site and a chat link
// are left out on purpose: no false alarm is worth one more hit. Only http and
// https take these rules; `mailto:` is judged apart.
var personalLocatorShapes = []personalLocatorShape{
	{
		host: func(h string) bool { return strings.HasSuffix(h, "-my.sharepoint.com") },
		path: hasPathSegment("personal"),
		kind: "personal OneDrive folder",
	},
	{host: oneOfHosts("onedrive.live.com"), path: func(string) bool { return true }, kind: "personal OneDrive"},
	{host: oneOfHosts("outlook.office.com", "outlook.office365.com", "outlook.live.com"), path: underMail, kind: "web mail message"},
	{host: oneOfHosts("mail.google.com"), path: underMail, kind: "web mail message"},
	{host: oneOfHosts("drive.google.com"), path: hasPathSegment("my-drive"), kind: "personal Google Drive"},
}

func oneOfHosts(hosts ...string) func(string) bool {
	return func(h string) bool { return slices.Contains(hosts, h) }
}

func hasPathSegment(segment string) func(string) bool {
	return func(p string) bool { return slices.Contains(strings.Split(p, "/"), segment) }
}

func underMail(p string) bool { return strings.HasPrefix(p, "/mail/") }

// personalLocatorKind names the kind of personal place locator points to, or ""
// when it is none of the listed shapes. A locator with a placeholder is skipped
// whole: nothing in the page says where the key points.
func personalLocatorKind(locator string) string {
	locator = strings.TrimSpace(locator)
	if locator == "" || strings.Contains(locator, "{{") {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(locator), "mailto:") {
		return "mailbox address"
	}
	// The fragment says nothing about the place, and a feed's message id there
	// need not be a valid URL escape.
	locator, _, _ = strings.Cut(locator, "#")
	u, err := url.Parse(locator)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	host, path := strings.ToLower(u.Hostname()), strings.ToLower(u.Path)
	for _, s := range personalLocatorShapes {
		if s.host(host) && s.path(path) {
			return s.kind
		}
	}
	return ""
}

// locatorPersonalObservation is locator_personal for one page: a live Source
// whose locator points into one person's mailbox or drive. The message never
// holds the locator, its host or its path: a locator can hold a person's
// address, and a tenant name is in the host.
func locatorPersonalObservation(id okf.ConceptID, fm *okf.Frontmatter, status string) (Finding, bool) {
	if !kb.IsSourceType(fm.Type()) || kb.IsRetired(status) {
		return Finding{}, false
	}
	v, _ := fm.Get("locator")
	locator, _ := v.(string)
	kind := personalLocatorKind(locator)
	if kind == "" {
		return Finding{}, false
	}
	return newObservation("locator_personal", Finding{
		Path:    string(id),
		Message: "the locator points to a person's " + kind + ", which goes when that person leaves; ask its owner or the operator to move the document to a shared place, then update the locator",
	}), true
}
