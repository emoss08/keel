package seedfile

import (
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"sync"

	"golang.org/x/crypto/argon2"
)

// The argon2id parameters of !hash: OWASP's minimum (19 MiB, two passes, one lane), which every
// verifier reads back from the PHC string, so applications need not share them.
const (
	argonMemory  = 19456
	argonTime    = 2
	argonThreads = 1
	argonKeyLen  = 32
	argonSaltLen = 16
)

// hashExpr is !hash argon2id <text>: a PHC string whose salt is derived from the seed's name and
// the row's path, so the same file always yields the same hash. A row's hash is computed once,
// when it is first written; a generated row's salt also takes its index.
type hashExpr struct {
	seed      string
	path      string
	text      string
	generated bool
	once      func() string
}

// newHashExpr returns the hash of text for the row at path of seed.
func newHashExpr(seedName, path, text string, generated bool) *hashExpr {
	e := &hashExpr{seed: seedName, path: path, text: text, generated: generated}
	e.once = sync.OnceValue(func() string { return argonPHC(seedName, path, text) })
	return e
}

func (e *hashExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	if e.generated {
		return appendString(b, argonPHC(e.seed, e.path+"#"+strconv.Itoa(ev.index), e.text)), nil
	}
	return appendString(b, e.once()), nil
}

// argonPHC hashes text with the salt sha256("keel/seedfile/salt\x00" + seed + "\x00" + path).
func argonPHC(seedName, path, text string) string {
	sum := sha256.Sum256([]byte("keel/seedfile/salt\x00" + seedName + "\x00" + path))
	salt := sum[:argonSaltLen]
	key := argon2.IDKey([]byte(text), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	enc := base64.RawStdEncoding
	return "$argon2id$v=" + strconv.Itoa(argon2.Version) + "$m=" + strconv.Itoa(argonMemory) + ",t=" +
		strconv.Itoa(argonTime) + ",p=" + strconv.Itoa(argonThreads) + "$" + enc.EncodeToString(salt) + "$" +
		enc.EncodeToString(key)
}
