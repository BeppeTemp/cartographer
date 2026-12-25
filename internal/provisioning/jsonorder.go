package provisioning

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/jsonorder"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// jsonLayout is what an ordinary map round trip of a JSON object loses: the key
// order of every object read, the indent unit and whether the file ended with a
// newline (#1198). The mechanism lives in internal/jsonorder, which the
// configurator uses too (#1502). It also carries the bytes the object was parsed
// from, the baseline the write is checked against.
type jsonLayout struct {
	*jsonorder.Layout
	base    []byte
	existed bool
}

func guarded[A, B any](path string, edit func() (A, B, error)) (a A, b B, err error) {
	err = configurator.GuardedEdit(path, func() error {
		a, b, err = edit()
		return err
	})
	return a, b, err
}

// AfterJSONRead is a test seam, run between the read of a JSON file and its write.
var AfterJSONRead = func() {}

// loadOrderedJSONObject is loadJSONObject plus the layout saveOrderedJSONObject
// writes back. Numbers are kept as written (json.Number). A missing file is an
// empty object, written with a two-space indent and a final newline.
func loadOrderedJSONObject(path string) (map[string]interface{}, *jsonLayout, error) {
	data, err := os.ReadFile(path)
	AfterJSONRead()
	if errors.Is(err, os.ErrNotExist) {
		return map[string]interface{}{}, &jsonLayout{Layout: jsonorder.NewLayout()}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("provisioning: read %s: %w", path, err)
	}
	m, layout, err := jsonorder.Parse(data)
	if err != nil {
		return nil, nil, fmt.Errorf("provisioning: parse %s: %w", path, err)
	}
	return m, &jsonLayout{Layout: layout, base: data, existed: true}, nil
}

// saveOrderedJSONObject is saveJSONObject writing m in layout: the keys of an
// object read from the file in their original order (a key added to it goes
// after them, sorted), the file's indent and its final newline. HTML characters
// are not escaped: a hook command's `&&` stays as written. A file changed since
// the load is not written (safewrite.ErrChangedUnderneath).
func saveOrderedJSONObject(baseDir, path string, m map[string]interface{}, layout *jsonLayout) error {
	data, err := jsonorder.Marshal(m, layout.Layout)
	if err != nil {
		return fmt.Errorf("provisioning: serialize %s: %w", path, err)
	}
	if err := mkdirAllNoFollow(baseDir, filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("provisioning: mkdir %s: %w", filepath.Dir(path), err)
	}
	if _, err := safewrite.WriteFileAtomicNoFollowIfUnchanged(baseDir, path, data, 0o644, layout.base, layout.existed); err != nil {
		return fmt.Errorf("provisioning: write %s: %w", path, err)
	}
	return nil
}
