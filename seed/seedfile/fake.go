package seedfile

import (
	"crypto/sha256"
	"encoding/binary"
	"math/rand/v2"
	"strconv"
	"strings"
)

// fakeKinds lists what !fake writes, by name. Each draws from r only, so a value depends on its
// seed text alone; index is the generated row's index (0 for a written row), which keeps the
// emails of generated rows unique.
var fakeKinds = map[string]func(r *rand.Rand, index int) string{
	"firstName": func(r *rand.Rand, _ int) string { return pick(r, firstNames) },
	"lastName":  func(r *rand.Rand, _ int) string { return pick(r, lastNames) },
	"name":      func(r *rand.Rand, _ int) string { return pick(r, firstNames) + " " + pick(r, lastNames) },
	"company": func(r *rand.Rand, _ int) string {
		return pick(r, lastNames) + " " + pick(r, companyWords) + " " + pick(r, companySuffixes)
	},
	"email": func(r *rand.Rand, index int) string {
		return strings.ToLower(pick(r, firstNames)+"."+pick(r, lastNames)) + "." + strconv.Itoa(index) +
			"@" + pick(r, emailDomains)
	},
	"phone": func(r *rand.Rand, _ int) string {
		return "+1-555-" + digits(r, 3) + "-" + digits(r, 4)
	},
	"street": func(r *rand.Rand, _ int) string {
		return strconv.Itoa(100+r.IntN(9900)) + " " + pick(r, streetNames) + " " + pick(r, streetSuffixes)
	},
	"city":       func(r *rand.Rand, _ int) string { return pick(r, cities) },
	"state":      func(r *rand.Rand, _ int) string { return pick(r, states) },
	"postalCode": func(r *rand.Rand, _ int) string { return digits(r, 5) },
	"word":       func(r *rand.Rand, _ int) string { return pick(r, words) },
	"sentence": func(r *rand.Rand, _ int) string {
		n := 6 + r.IntN(6)
		ws := make([]string, n)
		for i := range ws {
			ws[i] = pick(r, words)
		}
		s := strings.Join(ws, " ")
		return strings.ToUpper(s[:1]) + s[1:] + "."
	},
}

// fakeExpr is !fake <kind>: deterministic fake data seeded from the seed's name, the row's path
// and the column, and a generated row's index.
type fakeExpr struct {
	seed      string
	kind      func(r *rand.Rand, index int) string
	min, max  int64
	isInt     bool
	generated bool
}

func (e *fakeExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	index := 0
	if e.generated {
		index = ev.index
	}
	r := seededRand(e.seed, index)
	if e.isInt {
		return strconv.AppendInt(b, e.min+r.Int64N(e.max-e.min+1), 10), nil
	}
	return appendString(b, e.kind(r, index)), nil
}

// seededRand returns a generator seeded from sha256(text, index).
func seededRand(text string, index int) *rand.Rand {
	h := sha256.New()
	h.Write([]byte(text))
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], uint64(index))
	h.Write(n[:])
	sum := h.Sum(nil)
	return rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16])))
}

func pick(r *rand.Rand, list []string) string { return list[r.IntN(len(list))] }

func digits(r *rand.Rand, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('0' + r.IntN(10))
	}
	return string(b)
}

var (
	firstNames = []string{"Ada", "Alan", "Amara", "Ben", "Carmen", "Chen", "Dana", "Diego", "Elena", "Emeka",
		"Farah", "Grace", "Hana", "Ivan", "Jada", "Jonas", "Kai", "Leila", "Lucas", "Maya", "Mateo", "Nadia",
		"Noah", "Omar", "Priya", "Quinn", "Rosa", "Sam", "Sofia", "Tariq", "Uma", "Victor", "Wen", "Yara",
		"Zoe"}
	lastNames = []string{"Abara", "Bauer", "Castillo", "Dubois", "Eriksen", "Fischer", "Garcia", "Haddad",
		"Ibrahim", "Jensen", "Kim", "Lopez", "Moreau", "Nakamura", "Okafor", "Patel", "Quintero", "Rossi",
		"Silva", "Tanaka", "Ueda", "Vargas", "Walker", "Xu", "Yilmaz", "Zhang"}
	companyWords    = []string{"Freight", "Logistics", "Transport", "Carriers", "Hauling", "Shipping", "Express", "Lines"}
	companySuffixes = []string{"Inc", "LLC", "Co", "Group", "Partners"}
	emailDomains    = []string{"example.com", "example.net", "example.org"}
	streetNames     = []string{"Oak", "Maple", "Cedar", "Pine", "Elm", "Harbor", "Lake", "Hill", "Mill", "River",
		"Park", "Station", "Market", "Union", "Church"}
	streetSuffixes = []string{"St", "Ave", "Rd", "Blvd", "Ln", "Dr", "Way", "Ct"}
	cities         = []string{"Springfield", "Riverton", "Fairview", "Lakeside", "Georgetown", "Franklin",
		"Clinton", "Madison", "Ashland", "Salem", "Greenville", "Oakdale", "Milton", "Dayton", "Bristol"}
	states = []string{"AL", "AK", "AZ", "AR", "CA", "CO", "CT", "DE", "FL", "GA", "HI", "ID", "IL", "IN", "IA",
		"KS", "KY", "LA", "ME", "MD", "MA", "MI", "MN", "MS", "MO", "MT", "NE", "NV", "NH", "NJ", "NM", "NY",
		"NC", "ND", "OH", "OK", "OR", "PA", "RI", "SC", "SD", "TN", "TX", "UT", "VT", "VA", "WA", "WV", "WI",
		"WY"}
	words = []string{"cargo", "route", "trailer", "dock", "freight", "load", "lane", "pallet", "carrier",
		"manifest", "depot", "haul", "shipment", "terminal", "yard", "dispatch", "convoy", "crate", "ramp",
		"bay", "transit", "permit", "axle", "tractor", "border", "harbor", "rail", "fleet", "driver", "stop"}
)
