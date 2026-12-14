package mcpserver

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/atlasext"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/webui"
)

// A plugin's Atlas page (page/, D2793) is plugin code, so it
// never runs on the Atlas origin. Its files are served with a header CSP
// `sandbox allow-scripts` (opaque origin, even in a tab of its own: no token,
// storage or DOM of the Atlas) and connect-src 'none' (no connection of its
// own), below a short-lived capability the server mints for a signed-in caller,
// because the iframe cannot carry the bearer: it reads that plugin's files at
// that digest and is no API credential.

// PluginPagePrefix is where page files are served, below the UI mount (a
// public path: the capability is the check).
const PluginPagePrefix = webui.MountPath + "plugin-pages/"

const pageCapTTL = 30 * time.Minute

// pageCSP is the policy of every page response: a constant no plugin string reaches.
const pageCSP = "sandbox allow-scripts; default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"

// PluginPage is the page of a pinned plugin whose pin says atlas_page: true.
type PluginPage struct {
	Plugin, Title, Description, Digest string
	files                              map[string][]byte
}

// NewPluginPage builds the page of a plugin from its page contribution; nil
// when the plugin has none.
func NewPluginPage(p *core.Plugin) *PluginPage {
	cs := p.Contributions["page"]
	if len(cs) == 0 {
		return nil
	}
	title := p.Manifest.DisplayName
	if title == "" {
		title = p.Manifest.Name
	}
	pg := &PluginPage{Plugin: p.Manifest.Name, Title: title, Description: p.Manifest.Description, Digest: p.Digest,
		files: map[string][]byte{}}
	for _, f := range cs[0].Files {
		pg.files[f.Path] = f.Content
	}
	return pg
}

type pluginPages struct {
	once  sync.Once
	key   []byte
	pages map[string]*PluginPage
}

// SetPluginPages hands the server the pages it may serve. Call it before
// serving.
func (m *MultiKBServer) SetPluginPages(pages []*PluginPage) {
	m.pages.pages = map[string]*PluginPage{}
	for _, p := range pages {
		m.pages.pages[p.Plugin] = p
	}
}

func (pp *pluginPages) macKey() []byte {
	pp.once.Do(func() {
		pp.key = make([]byte, 32)
		if _, err := rand.Read(pp.key); err != nil {
			panic("plugin pages: no randomness: " + err.Error())
		}
	})
	return pp.key
}

// mint returns the capability for a plugin's page at its digest.
func (pp *pluginPages) mint(plugin, digest string, exp time.Time) string {
	payload := plugin + "\x00" + digest + "\x00" + strconv.FormatInt(exp.Unix(), 10)
	mac := hmac.New(sha256.New, pp.macKey())
	mac.Write([]byte(payload))
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(payload)) + "." + enc.EncodeToString(mac.Sum(nil))
}

// open checks a capability and returns the page it grants, nil if none.
func (pp *pluginPages) open(capability string, now time.Time) *PluginPage {
	enc := base64.RawURLEncoding
	b64, sig, ok := strings.Cut(capability, ".")
	if !ok {
		return nil
	}
	payload, err1 := enc.DecodeString(b64)
	got, err2 := enc.DecodeString(sig)
	if err1 != nil || err2 != nil {
		return nil
	}
	mac := hmac.New(sha256.New, pp.macKey())
	mac.Write(payload)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return nil
	}
	parts := strings.Split(string(payload), "\x00")
	if len(parts) != 3 {
		return nil
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || now.Unix() > exp {
		return nil
	}
	p := pp.pages[parts[0]]
	if p == nil || p.Digest != parts[1] {
		return nil // a page approved again has a new digest: the old path dies
	}
	return p
}

// uiExtPage is one page in GET /extensions.
type uiExtPage struct {
	Plugin      string `json:"plugin"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

func (m *MultiKBServer) extPages() []uiExtPage {
	out := []uiExtPage{}
	for _, p := range m.pages.pages {
		out = append(out, uiExtPage{Plugin: p.Plugin, Title: p.Title, Description: p.Description})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Plugin < out[j].Plugin })
	return out
}

// uiPluginPageBody is the 200 body of GET /plugins/<plugin>/page.
type uiPluginPageBody struct {
	Plugin    string `json:"plugin"`
	URL       string `json:"url"`
	ExpiresAt string `json:"expires_at"`
}

// GET /plugins/<plugin>/page: a capability URL for the page's entry document.
func (m *MultiKBServer) uiPluginPage(w http.ResponseWriter, r *http.Request) {
	segs := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	plugin := segs[len(segs)-2]
	p := m.pages.pages[plugin]
	// The route sits behind the auth chain: a caller without a valid token
	// never gets here, so whoever reaches it is signed in.
	if p == nil {
		writeUINotFound(w)
		return
	}
	exp := time.Now().Add(pageCapTTL)
	writeUIJSON(w, http.StatusOK, uiPluginPageBody{Plugin: plugin,
		URL:       PluginPagePrefix + m.pages.mint(p.Plugin, p.Digest, exp) + "/" + atlasext.PageEntry,
		ExpiresAt: exp.UTC().Format(time.RFC3339)})
}

// servePluginPageFile serves one file of a page, below PluginPagePrefix.
func (m *MultiKBServer) servePluginPageFile(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", pageCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	capability, file, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, PluginPagePrefix), "/")
	p := m.pages.open(capability, time.Now())
	data, found := []byte(nil), false
	if ok && p != nil {
		data, found = p.files[file]
	}
	ctype, typed := atlasext.PageContentType(file)
	if !found || !typed {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}
