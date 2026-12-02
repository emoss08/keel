package keeltest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/emoss08/keel/seed"
)

// keyPrefix starts the key of every template Clone builds, so its templates are told apart from
// those keel's CLI builds for an application.
const keyPrefix = "keeltest:"

// key returns the template's key, which joins the migrations' fingerprint in its name, and the
// seeds the template applies. The key hashes the seed environment and the name and fingerprint of
// every seed applied, in dependency order.
func (o TemplateOptions) key() (string, []string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00", o.SeedOptions.Environment)
	var only []string
	if o.Seeds != nil {
		fps, err := o.Seeds.Fingerprints()
		if err != nil {
			return "", nil, err
		}
		for _, s := range o.Seeds.Seeds() {
			if s.Kind == seed.Fixture && !o.Fixtures {
				continue
			}
			only = append(only, s.Name)
			fmt.Fprintf(h, "%s\x00%s\x00", s.Name, fps[s.Name])
		}
	}
	return keyPrefix + hex.EncodeToString(h.Sum(nil))[:16], only, nil
}
