package kb

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

var (
	tPNG  = append([]byte("\x89PNG\r\n\x1a\n"), "rest"...)
	tJPG  = []byte("\xFF\xD8\xFF\xE0jfif")
	tGIF  = []byte("GIF89a....")
	tWEBP = []byte("RIFF\x00\x00\x00\x00WEBPVP8 ")
	tAVIF = []byte("\x00\x00\x00\x1cftypavif\x00\x00")
	tPDF  = []byte("%PDF-1.7\n")
	tZIP  = []byte("PK\x03\x04rest")
	tOLE  = []byte("\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1rest")
	tTXT  = []byte("hello world\n")
	tBIN  = []byte("\x00\x01\x02\xfe\xfd")
)

// AC-asset-check-1, AC-asset-check-2, AC-asset-check-3
func TestAssetSigTable(t *testing.T) {
	good := map[string][]byte{
		"a.png": tPNG, "a.jpg": tJPG, "a.jpeg": tJPG, "a.gif": tGIF, "a.webp": tWEBP, "a.avif": tAVIF,
		"a.pdf": tPDF, "a.zip": tZIP, "a.docx": tZIP, "a.xlsx": tZIP, "a.pptx": tZIP,
		"a.docx2": tTXT, "a.csv": tBIN, "noext": tTXT,
	}
	for name, data := range good {
		if err := CheckAssetSignature(name, data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, n := range []string{"a.docx", "a.xlsx", "a.pptx"} {
		if err := CheckAssetSignature(n, tOLE); err != nil {
			t.Errorf("%s OLE2: %v", n, err)
		}
	}
	bad := []struct {
		name     string
		data     []byte
		detected string
	}{
		{"a.jpg", tPNG, "png"}, {"a.png", tJPG, "jpeg"}, {"a.png", tGIF, "gif"}, {"a.png", tWEBP, "webp"},
		{"a.png", tAVIF, "avif"}, {"a.pdf", tTXT, "text"}, {"a.png", tPDF, "pdf"}, {"a.pdf", tZIP, "zip"},
		{"a.docx", tTXT, "text"}, {"a.xlsx", tBIN, "binary data"}, {"a.pptx", tPNG, "png"},
		{"a.zip", tOLE, "encrypted office document"}, {"a.png", nil, "empty"}, {"a.zip", []byte{}, "empty"},
		{"a.avif", []byte("\x00\x00\x00\x1cftypheic\x00\x00"), "binary data"},
		{"a.gif", tTXT, "text"}, {"a.webp", tTXT, "text"},
	}
	for _, c := range bad {
		err := CheckAssetSignature(c.name, c.data)
		var se *AssetSignatureError
		if !errors.As(err, &se) {
			t.Errorf("%s: want a mismatch, got %v", c.name, err)
			continue
		}
		if se.Detected != c.detected {
			t.Errorf("%s: detected %q, want %q", c.name, se.Detected, c.detected)
		}
		if !strings.Contains(err.Error(), "extension ."+se.Ext) || !strings.Contains(err.Error(), c.detected) {
			t.Errorf("%s: message %q", c.name, err)
		}
	}
}

func TestAssetSigExtension(t *testing.T) {
	if err := CheckAssetSignature("SHOT.PNG", tPNG); err != nil {
		t.Error(err)
	}
	if err := CheckAssetSignature("SHOT.PNG", tTXT); err == nil {
		t.Error("upper-case extension not checked")
	}
	if err := CheckAssetSignature("a.tar.gz.png", tTXT); err == nil {
		t.Error("last extension not checked")
	}
	if err := CheckAssetSignature("a.tar.gz.png", tPNG); err != nil {
		t.Error(err)
	}
}

// AC-asset-check-4
func TestAssetSigPDFWindowAndPolyglot(t *testing.T) {
	at := func(n int) []byte { return append(bytes.Repeat([]byte("x"), n), "%PDF-1.4"...) }
	for _, n := range []int{1, 600} {
		if err := CheckAssetSignature("a.pdf", at(n)); err != nil {
			t.Errorf("pdf at %d: %v", n, err)
		}
	}
	if err := CheckAssetSignature("a.pdf", at(1100)); err == nil {
		t.Error("pdf at 1100 accepted")
	}
	// The stated non-goal: a polyglot passes.
	if err := CheckAssetSignature("a.png", append(append([]byte{}, tPNG...), tZIP...)); err != nil {
		t.Error(err)
	}
	if err := CheckAssetSignature("a.gif", []byte("GIF89a plain text after")); err != nil {
		t.Error(err)
	}
}

func TestAssetSigMessageHoldsNoContent(t *testing.T) {
	for _, data := range [][]byte{[]byte("SECRETTEXT-123"), []byte("\x00SECRETBIN\x01")} {
		err := CheckAssetSignature("dir/a\nb.png", data)
		if err == nil {
			t.Fatal("accepted")
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("message holds content: %q", err)
		}
		if strings.ContainsAny(err.Error(), "\n\x1b") || !strings.Contains(err.Error(), `a\x0ab.png`) {
			t.Errorf("path not escaped: %q", err)
		}
		if !errors.Is(err, ErrAssetSignature) || errors.Is(err, okf.ErrInvalidPath) {
			t.Errorf("sentinels: %v", err)
		}
	}
}

type countReader struct {
	r io.Reader
	n int
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// AC-asset-check-5
func TestAssetSigCheckAssetAt(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good.png", tPNG)
	bad := write("bad.png", tTXT)
	if err := CheckAssetAt(good, "good.png"); err != nil {
		t.Error(err)
	}
	if err := CheckAssetAt(bad, "bad.png"); !errors.Is(err, ErrAssetSignature) {
		t.Errorf("bad: %v", err)
	}
	if err := CheckAssetAt(bad, "bad.csv"); err != nil {
		t.Errorf("unchecked ext: %v", err)
	}
	if err := CheckAssetAt(filepath.Join(dir, "missing.png"), "missing.png"); err != nil {
		t.Errorf("missing: %v", err)
	}
	if err := CheckAssetAt(dir, "dir.png"); err != nil {
		t.Errorf("directory: %v", err)
	}
	link := filepath.Join(dir, "link.png")
	if err := os.Symlink(bad, link); err == nil {
		if err := CheckAssetAt(link, "link.png"); err != nil {
			t.Errorf("symlink followed: %v", err)
		}
	}
	big := write("big.png", bytes.Repeat([]byte("x"), AssetMaxFileSize+1))
	if err := CheckAssetAt(big, "big.png"); err != nil {
		t.Errorf("over the cap: %v", err)
	}
	cr := &countReader{r: bytes.NewReader(bytes.Repeat([]byte{0xff}, 100000))}
	if err := checkAssetReader(cr, "a.png"); err == nil {
		t.Error("accepted")
	}
	if cr.n > 1024 {
		t.Errorf("read %d bytes", cr.n)
	}
}

func utf16Bytes(s string, bigEndian bool) []byte {
	out := []byte{0xFF, 0xFE}
	if bigEndian {
		out = []byte{0xFE, 0xFF}
	}
	for _, u := range utf16.Encode([]rune(s)) {
		if bigEndian {
			out = append(out, byte(u>>8), byte(u))
		} else {
			out = append(out, byte(u), byte(u>>8))
		}
	}
	return out
}

// AC-asset-check-7, AC-asset-check-9
func TestAssetSigSVGAccepted(t *testing.T) {
	cases := map[string][]byte{
		"plain":       []byte(`<svg/>`),
		"namespaced":  []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1"><rect/></svg>`),
		"declaration": []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<svg/>\n"),
		"utf8 bom":    []byte("\xEF\xBB\xBF<svg/>"),
		"trailing":    []byte("<svg/>\n<!-- c -->\n<?pi x?>\n"),
		"doctype":     []byte("<?xml version=\"1.0\"?><!DOCTYPE svg [<!ENTITY ns \"http://www.w3.org/2000/svg\">]><svg xmlns=\"&ns;\"/>"),
		"unknown ent": []byte(`<svg><text>a&nbsp;b</text></svg>`),
		"latin1":      []byte("<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><svg><text>caf\xe9</text></svg>"),
		"unknown enc": []byte("<?xml version=\"1.0\" encoding=\"x-made-up\"?><svg/>"),
		"utf16 le":    utf16Bytes("<svg/>", false),
		"utf16 be":    utf16Bytes("<?xml version=\"1.0\" encoding=\"UTF-16\"?><svg/>", true),
		"late root":   []byte("<!--" + strings.Repeat("c", 600) + "--><svg/>"),
		"script":      []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
	}
	for name, data := range cases {
		if err := CheckAssetSignature("a.svg", data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// AC-asset-check-8
func TestAssetSigSVGRefused(t *testing.T) {
	cases := []struct {
		name     string
		data     []byte
		detected string
	}{
		{"two roots", []byte(`<svg xmlns="x"/><html><script>1</script></html>`), "xml"},
		{"two svg", []byte(`<svg/><svg/>`), "xml"},
		{"html root", []byte(`<html><body>x</body></html>`), "xml"},
		{"html after", []byte("<svg/>\n<b>x</b>"), "xml"},
		{"text after", []byte("<svg/> trailing text"), "text"},
		{"text before", []byte("lead <svg/>"), "text"},
		{"cdata after", []byte("<svg/><![CDATA[x]]>"), "text"},
		{"text file", []byte("just words\n"), "text"},
		{"html page", []byte("<!DOCTYPE html><html><br><p>x</html>"), "xml"},
		{"empty", nil, "empty"},
		{"binary", []byte{0, 1, 2, 3}, "binary data"},
		{"png", tPNG, "png"},
		{"unclosed", []byte("<svg><g>"), "text"},
		{"too deep", []byte(strings.Repeat("<a>", svgMaxDepth+2)), "text"},
	}
	for _, c := range cases {
		err := CheckAssetSignature("a.svg", c.data)
		var se *AssetSignatureError
		if !errors.As(err, &se) || se.Detected != c.detected {
			t.Errorf("%s: %v (want detected %q)", c.name, err, c.detected)
		}
	}
	// An SVG under another extension is named svg.
	err := CheckAssetSignature("a.png", []byte("<svg/>"))
	var se *AssetSignatureError
	if !errors.As(err, &se) || se.Detected != "svg" {
		t.Errorf("svg under .png: %v", err)
	}
}

func TestAssetSigSVGReadBound(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.svg")
	if err := os.WriteFile(big, bytes.Repeat([]byte(" "), AssetMaxFileSize+10), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckAssetAt(big, "big.svg"); err != nil {
		t.Errorf("over the cap: %v", err)
	}
	cr := &countReader{r: bytes.NewReader(bytes.Repeat([]byte{' '}, AssetMaxFileSize+5000))}
	if err := checkAssetReader(cr, "a.svg"); err != nil {
		t.Errorf("grown svg: %v", err)
	}
	if cr.n > AssetMaxFileSize+1 {
		t.Errorf("read %d bytes", cr.n)
	}
	good := filepath.Join(dir, "good.svg")
	if err := os.WriteFile(good, []byte("<svg/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckAssetAt(good, "good.svg"); err != nil {
		t.Error(err)
	}
}

// AC-asset-check-6
func TestAssetSigWriteAsset(t *testing.T) {
	k := expandedAssetKB(t)
	_, err := k.WriteAsset("map/owner", "shot.png", []byte("SECRETTEXT"), "", nil)
	if !errors.Is(err, ErrAssetSignature) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("create: %v", err)
	}
	if _, _, err := k.ReadAsset("map/owner", "shot.png"); err == nil {
		t.Fatal("a refused asset was written")
	}
	// The size refusal comes before the signature one, the signature one before the path one.
	if _, err := k.WriteAsset("map/owner", "../x.png", []byte("text"), "", nil); !errors.Is(err, ErrAssetSignature) {
		t.Errorf("order: %v", err)
	}
	first, err := k.WriteAsset("map/owner", "shot.png", tPNG, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.WriteAsset("map/owner", "shot.png", tTXT, first.SHA256, nil); !errors.Is(err, ErrAssetSignature) {
		t.Fatalf("overwrite: %v", err)
	}
	got, _, err := k.ReadAsset("map/owner", "shot.png")
	if err != nil || !bytes.Equal(got, tPNG) {
		t.Errorf("overwrite changed the file: %q %v", got, err)
	}
	if _, err := k.WriteAsset("map/owner", "d.svg", []byte("<svg/>"), "", nil); err != nil {
		t.Errorf("svg: %v", err)
	}
	if _, err := k.WriteAsset("map/owner", "page.svg", []byte("<html/>"), "", nil); !errors.Is(err, ErrAssetSignature) {
		t.Errorf("html svg: %v", err)
	}
}

// A file is judged by its own extension's rule: an SVG that quotes a PDF
// header is an SVG, a PDF named .svg is refused and named pdf.
func TestAssetSigOwnExtensionRule(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><title>%PDF-1.7 sample</title></svg>`)
	if err := CheckAssetSignature("a.svg", svg); err != nil {
		t.Errorf("svg quoting a pdf header: %v", err)
	}
	err := CheckAssetSignature("a.svg", tPDF)
	var se *AssetSignatureError
	if !errors.As(err, &se) || se.Detected != "pdf" {
		t.Errorf("pdf named .svg: %v", err)
	}
	// A zip-like or pdf-like prefix does not mask a PNG either.
	if err := CheckAssetSignature("a.png", append(append([]byte{}, tPNG...), "%PDF-"...)); err != nil {
		t.Errorf("png quoting a pdf header: %v", err)
	}
}

// The kind a refusal names is the same on the three paths (asset_write,
// concept_transfer, lint) for a well-formed XML document over the probe.
func TestAssetSigDetectedSameOnEveryPath(t *testing.T) {
	doc := []byte("<doc>" + strings.Repeat("<a>x</a>", 300) + "</doc>")
	if len(doc) <= assetSigProbe {
		t.Fatal("document must exceed the probe")
	}
	var want string
	var se *AssetSignatureError
	if err := CheckAssetSignature("a.png", doc); !errors.As(err, &se) {
		t.Fatalf("whole body: %v", err)
	}
	want = se.Detected
	dir := t.TempDir()
	f := filepath.Join(dir, "a.png")
	if err := os.WriteFile(f, doc, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"CheckAssetAt":     CheckAssetAt(f, "a.png"),
		"checkAssetReader": checkAssetReader(bytes.NewReader(doc), "a.png"),
	} {
		var e *AssetSignatureError
		if !errors.As(err, &e) || e.Detected != want {
			t.Errorf("%s: %v (want %q)", name, err, want)
		}
	}
	// The same document short enough for the probe is named xml everywhere.
	short := []byte("<doc><a/></doc>")
	if err := CheckAssetSignature("a.png", short); !errors.As(err, &se) || se.Detected != "xml" {
		t.Errorf("short xml: %v", err)
	}
}
