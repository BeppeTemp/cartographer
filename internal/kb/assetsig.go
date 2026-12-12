package kb

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// ErrAssetSignature is the class of a refusal because the leading bytes of an
// asset do not match its extension. It is a content problem, so it does not
// wrap okf.ErrInvalidPath, which handlers read as a bad path.
var ErrAssetSignature = errors.New("asset signature mismatch")

// AssetSignatureError names the mismatch: the KB-relative path, the extension
// (lower-case, no dot) and the type the bytes were detected as. It never holds
// a byte of the content.
type AssetSignatureError struct {
	Path, Ext, Detected string
}

func (e *AssetSignatureError) Error() string {
	return fmt.Sprintf("asset %s: the content is %s, not a %s file (extension .%s)", escapeControl(e.Path), e.Detected, e.Ext, e.Ext)
}

// Is reports ErrAssetSignature.
func (e *AssetSignatureError) Is(target error) bool { return target == ErrAssetSignature }

// escapeControl writes a control character of a path as \xNN so a refusal
// message cannot carry a line break or a terminal sequence.
func escapeControl(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			fmt.Fprintf(&b, "\\x%02x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// assetSigProbe is how many leading bytes the signature check reads for every
// extension but .svg, which is judged on the whole file (at most the cap).
const assetSigProbe = 1024

var (
	sigPNG  = []byte("\x89PNG\r\n\x1a\n")
	sigJPEG = []byte("\xFF\xD8\xFF")
	sigZip1 = []byte("PK\x03\x04")
	sigZip2 = []byte("PK\x05\x06") // an empty archive
	sigOLE2 = []byte("\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1")
)

// assetSigKinds maps a checked extension to the detected types it accepts.
// An extension absent here has no signature and takes any bytes.
var assetSigKinds = map[string][]string{
	"png":  {"png"},
	"jpg":  {"jpeg"},
	"jpeg": {"jpeg"},
	"gif":  {"gif"},
	"webp": {"webp"},
	"avif": {"avif"},
	"pdf":  {"pdf"},
	"zip":  {"zip"},
	"docx": {"zip", "encrypted office document"},
	"xlsx": {"zip", "encrypted office document"},
	"pptx": {"zip", "encrypted office document"},
	"svg":  {"svg"},
}

// assetSigExt is the last extension of name, lower-cased, without the dot.
func assetSigExt(name string) string {
	return strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
}

// AssetHasSignature reports whether the extension of name is checked.
func AssetHasSignature(name string) bool {
	_, ok := assetSigKinds[assetSigExt(name)]
	return ok
}

// detectAssetType names what the leading bytes look like, by the first rule
// that matches. It only names a refused content: acceptance is judged by the
// rule of the file's own extension (assetKindMatches), so a prefix that looks
// like another type never masks the right one. It reads at most assetSigProbe
// bytes, whatever data holds, so every caller names the same kind.
func detectAssetType(data []byte) string {
	head := data[:min(len(data), assetSigProbe)]
	for _, k := range assetKindOrder {
		if assetKindMatches(k, head) {
			return k
		}
	}
	if len(head) == 0 {
		return "empty"
	}
	// A document that parses as XML is named by its root; this runs only
	// where nothing above matched, so a refusal pays for it, never an
	// accepted PNG.
	if k := xmlKind(head); k != "" {
		return k
	}
	text := head[:min(len(head), 512)]
	if !bytes.Contains(text, []byte{0}) && (utf8.Valid(text) || utf8.Valid(text[:len(text)-min(len(text), utf8.UTFMax-1)])) {
		return "text"
	}
	return "binary data"
}

// assetKindOrder is the order detectAssetType names a content in.
var assetKindOrder = []string{"png", "jpeg", "gif", "webp", "avif", "pdf", "zip", "encrypted office document"}

// assetKindMatches reports whether data (the probe, or the whole file for
// "svg") has the signature of one kind.
func assetKindMatches(kind string, head []byte) bool {
	switch kind {
	case "png":
		return bytes.HasPrefix(head, sigPNG)
	case "jpeg":
		return bytes.HasPrefix(head, sigJPEG)
	case "gif":
		return bytes.HasPrefix(head, []byte("GIF87a")) || bytes.HasPrefix(head, []byte("GIF89a"))
	case "webp":
		return len(head) >= 12 && bytes.HasPrefix(head, []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP"))
	case "avif":
		return len(head) >= 12 && bytes.Equal(head[4:8], []byte("ftyp")) && (bytes.Equal(head[8:12], []byte("avif")) || bytes.Equal(head[8:12], []byte("avis")))
	case "pdf":
		return bytes.Contains(head[:min(len(head), assetSigProbe)], []byte("%PDF-"))
	case "zip":
		return bytes.HasPrefix(head, sigZip1) || bytes.HasPrefix(head, sigZip2)
	case "encrypted office document":
		return bytes.HasPrefix(head, sigOLE2)
	case "svg":
		return xmlKind(head) == "svg"
	}
	return false
}

// CheckAssetSignature refuses data whose leading bytes do not match the
// extension of name (D2790). Only the last extension is read,
// case-insensitively; an extension with no signature takes any bytes. It is a
// mislabel check, not a content scan: a polyglot passes. Every writer of asset
// bytes must call it. A file is judged by the rule of its own extension, and
// the ordered detection only names what a refused content is.
func CheckAssetSignature(name string, data []byte) error {
	ext := assetSigExt(name)
	accepted, ok := assetSigKinds[ext]
	if !ok {
		return nil
	}
	for _, a := range accepted {
		h := data[:min(len(data), assetSigProbe)]
		if a == "svg" {
			h = data // the SVG rule reads the whole file (at most the cap)
		}
		if assetKindMatches(a, h) {
			return nil
		}
	}
	return &AssetSignatureError{Path: name, Ext: ext, Detected: detectAssetType(data)}
}

// CheckAssetAt checks the file at abs against the extension of name. A symlink,
// a non-regular file, a missing file and one larger than AssetMaxFileSize are
// not checked (nil): they are other findings' business. It reads at most
// assetSigProbe bytes, or the file (at most the cap) for an .svg.
func CheckAssetAt(abs, name string) error {
	if !AssetHasSignature(name) {
		return nil
	}
	info, err := os.Lstat(abs)
	if err != nil || !info.Mode().IsRegular() || info.Size() > AssetMaxFileSize {
		return nil
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil
	}
	defer f.Close()
	return checkAssetReader(f, name)
}

// CheckAssetFile is CheckAssetAt for the asset assetPath of the expanded
// concept id: the path is resolved as for a read (a symlink segment, a hidden
// one or a missing owner is an error that is not ErrAssetSignature), then the
// bytes on disk are judged. Lint calls it for what git brought.
func (kb *KB) CheckAssetFile(id okf.ConceptID, assetPath string) error {
	_, abs, err := kb.resolveAsset(id, assetPath, false)
	if err != nil {
		return err
	}
	return CheckAssetAt(abs, assetPath)
}

// checkAssetReader reads the probe from r and judges it.
func checkAssetReader(r io.Reader, name string) error {
	limit := int64(assetSigProbe)
	if assetSigExt(name) == "svg" {
		limit = AssetMaxFileSize + 1
	}
	head, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil || len(head) > AssetMaxFileSize {
		return nil // it grew after listing: oversized_asset's business
	}
	return CheckAssetSignature(name, head)
}

// svgMaxDepth bounds the element nesting the SVG walk follows: the decoder
// keeps a stack entry per open element, so a 10 MiB run of "<a>" must not
// grow it without limit. No real drawing nests that deep.
const svgMaxDepth = 1024

// xmlKind judges data as an XML document by shape, never for what it carries:
// "svg" for exactly one root element named svg (any namespace) followed by
// nothing but whitespace, comments and processing instructions; "xml" for a
// well-formed document with another root or more than one; "" for anything
// else (text around or after the root, a decoding error, no element). A
// DOCTYPE with an internal subset is fine: encoding/xml never expands a custom
// or external entity and never fetches anything, and non-strict mode tolerates
// an entity it does not know. UTF-16 (BOM) is converted first, a UTF-8 BOM
// skipped, and a declared charset is read as Latin-1 byte for rune (the check
// is about structure, so an unknown charset never refuses).
func xmlKind(data []byte) string {
	data = svgToUTF8(data)
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.CharsetReader = func(label string, in io.Reader) (io.Reader, error) {
		switch strings.ToLower(label) {
		case "utf-8", "utf8", "us-ascii", "utf-16", "utf16", "utf-16le", "utf-16be":
			return in, nil // utf-16 was converted above
		}
		raw, err := io.ReadAll(in)
		if err != nil {
			return nil, err
		}
		rs := make([]rune, len(raw))
		for i, b := range raw {
			rs[i] = rune(b)
		}
		return strings.NewReader(string(rs)), nil
	}
	roots, depth := 0, 0
	var root string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return ""
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				roots++
				if roots == 1 {
					root = t.Name.Local
				}
			}
			if depth++; depth > svgMaxDepth {
				return ""
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(t)) > 0 {
				return ""
			}
		}
	}
	switch {
	case roots == 0:
		return ""
	case roots == 1 && root == "svg":
		return "svg"
	}
	return "xml"
}

// svgToUTF8 converts a UTF-16 content (BOM FF FE or FE FF) to UTF-8 and
// skips a UTF-8 BOM.
func svgToUTF8(data []byte) []byte {
	if len(data) >= 2 && (data[0] == 0xFF && data[1] == 0xFE || data[0] == 0xFE && data[1] == 0xFF) {
		var order binary.ByteOrder = binary.LittleEndian
		if data[0] == 0xFE {
			order = binary.BigEndian
		}
		u := make([]uint16, 0, len(data)/2)
		for i := 2; i+1 < len(data); i += 2 {
			u = append(u, order.Uint16(data[i:]))
		}
		return []byte(string(utf16.Decode(u)))
	}
	return bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF"))
}
