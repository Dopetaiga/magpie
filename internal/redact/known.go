package redact

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"
)

// A value masked once is masked again wherever it is in a request, as it
// is, whatever is around it. The rules find a value by what is around it
// (DB_PASSWORD=, a bound an email may not touch), and the vendor answers
// about a placeholder in words of its own: "the password is {{SECRET_…}}",
// "write to {{EMAIL_…}}.". The agent reads the value there (Restore), and
// on the next turn that text comes back in the history, where no rule
// matches it. Matched as known, it goes as the same placeholder again.
//
// What is known is what values holds (in memory only, bounded by
// maxValues): the values of the placeholders made since magpie started,
// for every request alike, since a placeholder is the same for the same
// value whichever conversation it is in.

// minKnown is the shortest value matched as known. Shorter ones (a
// password of three letters in a URL, which the rule takes from its
// user:password@) would turn up all over ordinary text; 8 is what the rule
// for a password in an assignment asks of its value.
const minKnown = 8

type knownValue struct{ v, p, kind string }

var (
	// known are the values matched as known, by their first minKnown
	// bytes; guarded by mu, as values is
	known = map[string][]knownValue{}
	// A secret rule named USERNAME makes the same stand-in as a real
	// login. Keep its origin for signed text as long as values keeps the
	// stand-in. Like values, this is in memory only and guarded by mu.
	customNames = map[string]bool{}
	// Other secret and login placeholders for the same value, by the
	// winner's placeholder. A custom rule can mark a login later.
	otherSources = map[string][]string{}
	// knownBits has a bit for the first four bytes of each known value, so
	// most places in a text are passed over without a map lookup
	knownBits [1 << 14]uint64
	// knownGen changes whenever known does, with mu held; what Scrub
	// remembers is good only at the knownGen it was made at
	knownGen atomic.Uint64
)

func gram(s string, i int) uint32 {
	g := uint32(s[i]) | uint32(s[i+1])<<8 | uint32(s[i+2])<<16 | uint32(s[i+3])<<24
	return (g * 2654435761) >> 12 // 20 bits
}

// addKnown adds the value of placeholder p; called with mu held. The
// user's own words are left to Options.Words, which match them anywhere
// already, and are only as long as two letters.
func addKnown(p, v string) {
	kind := kindOf(p)
	if kind == "TERM" || len(v) < minKnown {
		return
	}
	head := v[:minKnown]
	for i, k := range known[head] {
		if k.v == v {
			// The same placeholder wins in any order. Carry the losers
			// over if the winner changes, then keep this pair's loser.
			winner, loser := k.p, p
			if p < k.p {
				winner, loser = p, k.p
				if others := otherSources[k.p]; len(others) > 0 {
					otherSources[p] = others
					delete(otherSources, k.p)
				}
				known[head][i] = knownValue{v, p, kind}
				knownGen.Add(1)
			}
			if kind := kindOf(loser); winner != loser && (kind == "USERNAME" || secretKind(kind)) {
				otherSources[winner] = append(otherSources[winner], loser)
			}
			return
		}
	}
	known[head] = append(known[head], knownValue{v, p, kind})
	g := gram(v, 0)
	knownBits[g/64] |= 1 << (g % 64)
	knownGen.Add(1)
}

// reindexKnown makes known again from values, after some were let go;
// called with mu held.
func reindexKnown() {
	for p := range customNames {
		if _, ok := values[p]; !ok {
			delete(customNames, p)
		}
	}
	known = map[string][]knownValue{}
	otherSources = map[string][]string{}
	knownBits = [1 << 14]uint64{}
	knownGen.Add(1)
	for p, v := range values {
		addKnown(p, v)
	}
}

// noteCustomName is called with mu held, before publishing the value
// to knownSpans. Finding it in a home folder doesn't erase its origin.
func noteCustomName(p, v string) {
	if len(v) >= minKnown && values[p] == v {
		customNames[p] = true
	}
}

// Append the independent kinds for the suffix by itself or the
// original name with the part that a masked word took from the start.
// Only the custom USERNAME rule can teach a name as a secret.
func knownName(prefix, v string, secrets []string) (bool, []string) {
	if len(prefix)+len(v) < minKnown {
		return false, secrets
	}
	mu.RLock()
	defer mu.RUnlock()
	s := prefix + v
	custom := false
	collect := func(p, kind string) {
		if kind == "USERNAME" {
			custom = custom || customNames[p] && values[p] == s
		} else if secretKind(kind) && values[p] == s {
			secrets = append(secrets, kind)
		}
	}
	for _, k := range known[s[:minKnown]] {
		if k.v == s {
			collect(k.p, k.kind)
			for _, p := range otherSources[k.p] {
				collect(p, kindOf(p))
			}
			break
		}
	}
	return custom, secrets
}

// kindOf is the kind in a placeholder: SECRET of {{SECRET_abcdefgh}}, or
// a made-up key's (shape.go); called with mu held.
func kindOf(p string) string {
	if k, ok := shapes[p]; ok {
		return k
	}
	if i := strings.LastIndexByte(p, '_'); i > 2 {
		return p[2:i]
	}
	return ""
}

// kindCats are the categories each kind of personal data is found under
// (Options.covers): a user name is under both home folders and user@host.
// A kind not in it is a secret's, the user's rules' among them.
var kindCats = func() map[string][]string {
	m := map[string][]string{}
	for _, r := range rules {
		kinds := r.groups
		if len(kinds) == 0 {
			kinds = []string{r.kind}
		}
		for _, k := range kinds {
			if r.cat != "" && !slices.Contains(m[k], r.cat) {
				m[k] = append(m[k], r.cat)
			}
		}
	}
	// and the model's: a name it found is personal data, not a secret
	for _, k := range modelKinds {
		if c := modelCat(k); c != "" && !slices.Contains(m[k], c) {
			m[k] = append(m[k], c)
		}
	}
	return m
}()

// coversKind says o masks a known value of kind: a personal one when one
// of the categories it is found under is on, any other when o masks
// secrets.
func (o Options) coversKind(kind string) bool {
	cats, ok := kindCats[kind]
	if !ok {
		return o.Secrets
	}
	for _, c := range cats {
		if o.covers(c) {
			return true
		}
	}
	return false
}

func secretKind(kind string) bool {
	_, personal := kindCats[kind]
	return kind != "" && kind != "TERM" && !personal
}

func (o Options) masksSecret(kind string) bool {
	return o.Secrets && secretKind(kind) && o.Actions[kind] != Warn
}

// A value the model alone found is known at the score it had: it is
// masked again as known only while the user's slider (Options.MinScore)
// is at or below that. Moving the slider up did nothing to what the model
// had found at a lower score, until magpie started again ("即使把匹配拉到
// 0.95，也是一样行为", _kaichen on X, 10-28). One any other finder found
// (a rule, the user's words or rules) is known whatever the slider says,
// as it was.

// ruleFound is a value's score where no model found it.
const ruleFound = 2

// scores are the values found, with the model's best score for each
// (ruleFound where anything else found it); guarded by mu.
var scores = map[string]float64{}

// noteScores keeps what found's values in s were found at.
func noteScores(s string, found []span) {
	if len(found) == 0 {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if len(scores) >= maxValues {
		// forgotten, a value is known whatever the slider says, as all
		// were before
		scores = map[string]float64{}
	}
	for _, f := range found {
		if f.by == ByKnown || f.end-f.start < minKnown {
			continue
		}
		v, sc := s[f.start:f.end], float64(ruleFound)
		if f.by == ByModel && f.score > 0 {
			sc = f.score
		}
		if old, ok := scores[v]; !ok || sc > old {
			scores[v] = sc
		}
	}
}

// knownSpans are where s has a known value o masks (coversKind). Where two
// start at the same place, the longer; one that starts inside another and
// runs on past it is there too, for apply to mask what it has past the
// first (pastUsers). The scan once went on from the end of each value it
// met, so such a value was never found: LisonFan's domain, known from
// their rule's hits, hid the token known as "cn/2dP9…" in
// https://aaa.com.cn/2dP9…vud/, and the token went as written whenever the
// domain did not (#8552, xMopf7RF on X).
func knownSpans(s string, o Options) []span {
	if !o.Secrets && !o.Personal || len(s) < minKnown {
		return nil
	}
	mu.RLock()
	defer mu.RUnlock()
	if len(known) == 0 {
		return nil
	}
	var out []span
	end := 0 // where the values found so far end
	for i := 0; i+minKnown <= len(s); i++ {
		if g := gram(s, i); knownBits[g/64]&(1<<(g%64)) == 0 {
			continue
		}
		var best *knownValue
		for j, k := range known[s[i:i+minKnown]] {
			if !o.coversKind(k.kind) {
				continue
			}
			sc, scored := scores[k.v]
			if scored && sc < o.MinScore {
				continue // the model's alone, under the slider
			}
			if scored && sc < ruleFound && k.kind == "SECRET" && wordsOnly(k.v) && !assignedSecret(s, i) {
				// words the model alone took for a secret, as modelFits
				// lets go now: what a magpie before it had remembered
				// (drizzle-orm, dniray on Discord, v0.1.1976)
				continue
			}
			if scored && sc < ruleFound && k.kind == "SECRET" && codeName(k.v) && !credentialAt(s, i) {
				// a name in code the model alone took for a secret, as
				// modelFits lets go: Fail2Ban, masked once (as a flag's
				// value, or by a magpie before codeName took it) went as
				// {{SECRET_…}} wherever the user wrote it after (Eiv92wa
				// on X)
				continue
			}
			if best != nil && len(k.v) <= len(best.v) || !strings.HasPrefix(s[i:], k.v) || !standsAlone(k.kind, s, i, i+len(k.v)) {
				continue
			}
			if packageAt(s, i, i+len(k.v)) {
				// the module an import loads, a manifest's dependency:
				// what masked it before had taken a package's name for a
				// secret (dniray, v0.1.1965)
				continue
			}
			best = &known[s[i:i+minKnown]][j]
		}
		if best != nil && i+len(best.v) > end {
			out = append(out, span{i, i + len(best.v), best.kind, ByKnown, 0, false})
			end = i + len(best.v)
		}
	}
	return out
}

// A name may have no known span (user = alice, or just the suffix
// after a masked word), or one from before a secret rule took it.
// Remember only the origin of a substitution, never a span to apply.
// Hash each text at most once here, however many names it has.
type nameHistory struct {
	text                    sentKey
	fresh, checked, hasRule bool
}

// protect lets the substitution repeat inside a word in signed text.
// Only a confirmed secret can teach another turn to do the same.
func (h *nameHistory) origin(s string, o Options, found []span, cut int, prefix, value string) (protect, confirmed bool) {
	if !o.sent || !o.Personal || !o.Secrets || len(prefix)+len(value) < minKnown || o.signed == nil && !h.fresh && len(o.Rules) == 0 {
		return false, false
	}
	if !h.checked {
		h.hasRule = slices.ContainsFunc(customRules(o.Rules), func(r rule) bool { return r.kind == "USERNAME" })
		h.checked = true
	}
	// A home rule can win a tie with a known secret. Keep the ordinary
	// winner and its hit, but let its stand-in protect the secret too.
	known := knownKindAt(found)
	// A later request can add signed text or turn SECRET back on.
	// Distinguish a fresh known login even on its first unsigned use.
	// A custom rule can also protect the whole name before the cut.
	login := known == "USERNAME" && (len(value) >= minKnown || h.hasRule)
	freshLogin := h.fresh && login
	if o.signed == nil && !h.hasRule && !freshLogin {
		return false, false
	}
	var buf [4]string
	complete, live := knownName("", value, buf[:0])
	var clipped bool
	if prefix != "" {
		clipped, live = knownName(prefix, value, live)
	}
	if o.signed == nil && !h.hasRule && (len(live) != 0 || complete || clipped) {
		return complete || clipped, complete
	}
	// As for sentKnown, editing the rule doesn't change a known value.
	// The keyed text binds Route, Secrets, Personal and Kinds. Include both
	// starts so a cropped value never vouches for another substitution.
	if h.text == (sentKey{}) {
		h.text = sentHash(sentNamesMasked, s, o)
	}
	var b [16 + 3*8 + 1]byte
	copy(b[:], h.text[:])
	binary.LittleEndian.PutUint64(b[16:], uint64(found[0].start))
	binary.LittleEndian.PutUint64(b[24:], uint64(cut))
	binary.LittleEndian.PutUint64(b[32:], uint64(found[0].end))
	originKey := func(origin byte) sentKey {
		b[len(b)-1] = origin
		k := sha256.Sum256(b[:])
		return sentKey(k[:16])
	}
	var independent bool
	if o.signed != nil {
		protect, independent = o.replaySecrets(originKey('t'), cut, found[0].end, known, live)
	}
	if h.hasRule {
		if nameRecorded(originKey('s'), complete) {
			return true, true
		}
		if prefix != "" && nameRecorded(originKey('c'), clipped) {
			// Only the longer value is a secret. Don't teach its tail.
			return true, false
		}
	} else if complete || clipped {
		return true, complete
	}
	if independent {
		// A known source set to Warn isn't an ambiguous old login.
		return protect, false
	}
	if login && !nameRecorded(originKey('u'), h.fresh) {
		// The same known login can have concealed a tool key in an
		// older memo. Keep its substitution without teaching a secret.
		return h.hasRule || o.masksSecret("SECRET"), false
	}
	return false, false
}

// found starts with the winning span, before pastUsers shortened it.
func knownKindAt(found []span) string {
	first := found[0]
	for _, f := range found {
		if f.start != first.start || f.end != first.end {
			break
		}
		if f.by == ByKnown {
			return f.kind
		}
	}
	return ""
}

// An origin ages out like any other text. Called with sentMemo held.
func nameOrigin(k sentKey) ([]sentPlace, bool) {
	if pl, ok := sentMemo.cur.get(k); ok {
		return pl, true
	}
	pl, ok := sentMemo.old.get(k)
	if ok {
		sentAdd(k, pl)
	}
	return pl, ok
}

func nameRecorded(k sentKey, record bool) bool {
	sentMemo.Lock()
	defer sentMemo.Unlock()
	if _, ok := nameOrigin(k); ok {
		return true
	}
	if record && sentAdd(k, nil) {
		sentChanged(k)
	}
	return record
}

// A saved known match already gives its own kind. Keep only additional
// independent kinds for this exact substitution, so each one's current
// action applies after restart. These places never enter ordinary matching.
func (o Options) replaySecrets(k sentKey, start, end int, known string, live []string) (protect, independent bool) {
	sentMemo.Lock()
	defer sentMemo.Unlock()
	pl, ok := nameOrigin(k)
	if !ok && len(live) == 0 {
		return o.masksSecret(known), secretKind(known)
	}
	var buf [4]string
	kinds := buf[:0]
	if ok && len(pl) == 0 {
		// The original tool-only record.
		kinds = append(kinds, "SECRET")
	}
	for _, p := range pl {
		kinds = append(kinds, sentNames.list[p.kind])
	}
	saved := len(kinds)
	for _, kind := range live {
		if kind != known && o.masksSecret(kind) && !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	if len(kinds) > saved {
		var sp []span
		if len(kinds) != 1 || kinds[0] != "SECRET" {
			for _, kind := range kinds {
				sp = append(sp, span{start: start, end: end, kind: kind, by: ByKnown})
			}
		}
		if places, ok := sentPlaces(sp); ok && sentAdd(k, places) {
			sentChanged(k)
		}
	}
	// A live kind set to Warn still identifies the source, even when
	// there was no earlier signed request and nothing was recorded.
	return o.masksSecret(known) || slices.ContainsFunc(kinds, o.masksSecret), true
}

// standsAlone says s[a:b] is the known value itself, not a piece of a
// longer one: a number with no letter or digit beside it (as the rules
// take one: 9f13800138000abc is a hash's piece), an email that is not part
// of a longer address (though a full stop may end the sentence after it),
// a secret with no letter or digit against it (twelve hex digits a rule of
// the user's took are also in the middle of a hash).
func standsAlone(kind, s string, a, b int) bool {
	before, after := byte(0), byte(0)
	if a > 0 {
		before = s[a-1]
	}
	if b < len(s) {
		after = s[b]
	}
	is := func(c byte, set string) bool { return c != 0 && strings.IndexByte(set, c) >= 0 }
	switch kind {
	case "PHONE", "BANK_CARD", "ID_CARD", "IBAN", "SSN", "PASSPORT", "SERIAL":
		return !is(before, alnum) && !is(after, alnum)
	case "IP", "MAC":
		// not a piece of a longer address or a version: 1.2.3.45, 1.2.3.4.5
		if is(before, alnum+".:") || is(after, alnum+":") {
			return false
		}
		return after != '.' || b+1 >= len(s) || !is(s[b+1], digits)
	case "USERNAME":
		return nameAlone(s, a, b)
	case "EMAIL":
		if is(before, alnum+"._%+-") || is(after, alnum+"_%+") {
			return false
		}
		// a.b@c.com.cn is another address; a.b@c.com. ends a sentence
		return !is(after, ".-") || b+1 >= len(s) || !is(s[b+1], alnum)
	}
	return !(is(before, alnum) && is(s[a], alnum)) && !(is(after, alnum) && is(s[b-1], alnum))
}

// A text sent before goes again as it went: the model's finds in it and
// the known values found in it the first time it was masked for a route
// are the ones masked in it there from then on. A value that became known
// since is masked in new text only, and so is one the model found in the
// text only since.
//
// An agent sends its whole conversation on every turn, and a vendor
// caches it by its bytes up to a mark (Anthropic's cache_control, the
// prefix OpenAI and DeepSeek cache on their own). A value found by a rule
// in a turn's tool output became known, and the next turn masked it again
// in the system prompt and every earlier message that had it as written:
// the prefix changed at its first block, and a 400K-token conversation was
// written to the cache whole instead of read (audie on Discord: cache_read
// 0 and cache_write 412,081 to 426,782 on four turns, ten seconds apart).
// The local model did the same: a tool's output it hadn't read in the
// request's wait (masking's defaultWait, pii.Partial) went with the rules'
// masking alone, and the next turn, the model having read it, masked a
// name in it, so everything from that message on was a new prompt to the
// vendor (vvrfxyz on X: dsh's cache hits fell with masking on; replayed
// on a Linux CPU, 12% of the history resent was rewritten).
//
// Masking it there keeps nothing from the vendor: the text went to it as
// written. That holds only where it went, so what is remembered is kept
// by Route, the providers the request could reach: on another route (the
// user picked another model, a provider of its own) the text is masked
// with what is known and found now. Within a route of several providers
// (fallbacks, a routing group's members) the text goes to a member that
// may not have had it, in the form any of them could have been sent it
// the first time. A request with no route (a search's query, an
// embedding's input: nothing a vendor caches) keeps the known values it
// first went with, and has the model's finds of now.
//
// What is remembered is a hash of the route, the text and of what o
// covers, keyed by the placeholders' key, and the places masked in it;
// nothing of a value. It is kept on disk too (sent_file.go), so a restart
// or an update sends a conversation going on as it went. A text no longer
// remembered (sentEntries) is masked with what is known and found then; a
// change to what o covers (a kind turned on, the model's threshold, the
// model itself) is another text.
const sentEntries = 1 << 17 // a text's model finds and its known values are two

// Distinct keys for model matches, known matches and the origins of
// masked names. Only the first two supply spans to ordinary matching.
const (
	sentModel byte = iota + 1
	sentKnown
	sentNamesMasked
)

var sentMemo struct {
	sync.Mutex
	cur, old sentGen
}

// sentKey is the first half of a text's keyed hash. 128 bits keep the
// texts remembered (2^18 at most) apart as well as 256 do, and a text is
// held in 20 bytes of a map where it took 56: a live magpie's 51,928
// texts held 5.8 MB, 1.9 MB this way (BenchmarkSentHeld).
type sentKey [16]byte

// sentPlace is a span as the memo keeps it: 24 bytes where a span is 64,
// its kind and finder's name an index into sentNames.
type sentPlace struct {
	start, end uint32
	score      float64
	kind, by   uint16
	bare       bool
}

// sentNames are the kinds and finders' names the memo's places name,
// each once; held with sentMemo. They are few (magpie's kinds, the
// user's own rules' and the finders), and never let go: a generation
// kept anywhere names them by index.
var sentNames struct {
	list []string
	at   map[string]uint16
}

// sentName is name's index in sentNames, false when it has no room left.
func sentName(name string) (uint16, bool) {
	if i, ok := sentNames.at[name]; ok {
		return i, true
	}
	if len(sentNames.list) > math.MaxUint16 {
		return 0, false
	}
	if sentNames.at == nil {
		sentNames.at = make(map[string]uint16)
	}
	i := uint16(len(sentNames.list))
	sentNames.list = append(sentNames.list, name)
	sentNames.at[name] = i
	return i, true
}

// sentGen is one generation of the memo. Nine texts in ten have nothing
// masked in them; their value is 0. Text v's places are, else,
// places[at[v-1]:at[v]], every text's in one slice: no slice of its own a
// text, and no map value of a slice's 24 bytes.
type sentGen struct {
	texts  map[sentKey]uint32
	at     []uint32
	places []sentPlace
}

// get is k's places: false when k is not in g; none for a text with
// nothing masked. They are g's own, not to be written.
func (g *sentGen) get(k sentKey) ([]sentPlace, bool) {
	v, ok := g.texts[k]
	return g.placesOf(v), ok
}

// placesOf is the places of the text whose value is v.
func (g *sentGen) placesOf(v uint32) []sentPlace {
	if v == 0 {
		return nil
	}
	return g.places[g.at[v-1]:g.at[v]]
}

// put remembers k's places, copied; false when g has no room for them.
func (g *sentGen) put(k sentKey, pl []sentPlace) bool {
	if g.texts == nil {
		g.texts = make(map[sentKey]uint32)
	}
	if len(pl) == 0 {
		g.texts[k] = 0
		return true
	}
	if uint64(len(g.places))+uint64(len(pl)) > math.MaxUint32 || len(g.at) >= math.MaxUint32 {
		return false
	}
	if len(g.at) == 0 {
		g.at = append(g.at, 0)
	}
	g.places = append(g.places, pl...)
	g.at = append(g.at, uint32(len(g.places)))
	g.texts[k] = uint32(len(g.at) - 1)
	return true
}

// sentPlaces is sp as the memo keeps it; false when a span can't be kept
// so (a place past 4 GB, no room for a name), and the text isn't
// remembered. Called with sentMemo held.
func sentPlaces(sp []span) ([]sentPlace, bool) {
	if len(sp) == 0 {
		return nil, true
	}
	pl := make([]sentPlace, len(sp))
	for i, s := range sp {
		if s.start < 0 || s.end < s.start || uint64(s.end) > math.MaxUint32 {
			return nil, false
		}
		kind, ok := sentName(s.kind)
		if !ok {
			return nil, false
		}
		by, ok := sentName(s.by)
		if !ok {
			return nil, false
		}
		pl[i] = sentPlace{start: uint32(s.start), end: uint32(s.end), score: s.score, kind: kind, by: by, bare: s.bare}
	}
	return pl, true
}

// sentSpansOf is pl as spans, a slice of the caller's own. Called with
// sentMemo held.
func sentSpansOf(pl []sentPlace) []span {
	if len(pl) == 0 {
		return nil
	}
	sp := make([]span, len(pl))
	for i, p := range pl {
		sp[i] = span{start: int(p.start), end: int(p.end), kind: sentNames.list[p.kind], by: sentNames.list[p.by], score: p.score, bare: p.bare}
	}
	return sp
}

// sentSpans is find()'s spans (modelSpans or knownSpans, as what says) for
// text going to a vendor: the same as the first time s was masked on
// o.Route under what o covers.
type pooledHMAC struct {
	h   hash.Hash
	key []byte
}

var sentHMACPool sync.Pool

func appendSentHeader(b []byte, what byte, o Options) []byte {
	b = strconv.AppendInt(b, int64(what), 10)
	b = append(b, 0)
	b = strconv.AppendQuote(b, o.Route)
	b = append(b, 0)
	b = strconv.AppendBool(b, o.Secrets)
	b = append(b, 0)
	b = strconv.AppendBool(b, o.Personal)
	b = append(b, 0)
	if what == sentModel {
		b = strconv.AppendBool(b, o.Model != nil)
		b = append(b, 0)
		b = strconv.AppendBool(b, o.NamesByModel)
		b = append(b, 0)
		b = strconv.AppendFloat(b, o.MinScore, 'g', -1, 64)
		b = append(b, 0)
		b = strconv.AppendQuote(b, o.ModelGeneration)
		b = append(b, 0)
	}
	if len(o.Kinds) > 0 {
		kinds := make([]string, 0, len(o.Kinds))
		for k, on := range o.Kinds {
			if on {
				kinds = append(kinds, k+"=true")
			} else {
				kinds = append(kinds, k+"=false")
			}
		}
		slices.Sort(kinds)
		for i, kv := range kinds {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, kv...)
		}
	}
	return append(b, 0)
}

func sentSpans(what byte, s string, o Options, find func() []span) []span {
	if !o.Secrets && !o.Personal || what == sentKnown && len(s) < minKnown {
		if what == sentKnown {
			return nil
		}
		return find()
	}
	if what == sentModel && (o.Model == nil || o.Route == "") {
		// no model: nothing to remember. No route (a search's query, an
		// embedding's input, nothing a vendor caches): what the model
		// finds now, wherever it goes
		return find()
	}
	sk := sentHash(what, s, o)
	sentMemo.Lock()
	loadSent()
	pl, ok := sentMemo.cur.get(sk)
	if !ok {
		if pl, ok = sentMemo.old.get(sk); ok {
			sentAdd(sk, pl) // still in use: kept past the next turnover
		}
	}
	var sp []span
	if ok {
		sp = sentSpansOf(pl)
	}
	sentMemo.Unlock()
	if ok && !slices.ContainsFunc(sp, func(x span) bool { return x.end > len(s) || x.start > x.end }) {
		return sp
	}
	sp = find()
	sentMemo.Lock()
	if pl, ok := sentPlaces(sp); ok && sentAdd(sk, pl) {
		sentChanged(sk) // a text new to the file, written for the next start
	}
	sentMemo.Unlock()
	return sp
}

func sentHash(what byte, s string, o Options) sentKey {
	curKey := key()
	ph, _ := sentHMACPool.Get().(*pooledHMAC)
	if ph == nil || !bytes.Equal(ph.key, curKey) {
		ph = &pooledHMAC{h: hmac.New(sha256.New, curKey), key: bytes.Clone(curKey)}
	} else {
		ph.h.Reset()
	}
	var hdr [256]byte
	ph.h.Write(appendSentHeader(hdr[:0], what, o))
	if len(s) > 0 {
		ph.h.Write(unsafe.Slice(unsafe.StringData(s), len(s)))
	}
	var k [32]byte
	ph.h.Sum(k[:0])
	sentHMACPool.Put(ph)
	return sentKey(k[:16])
}

// sentAdd is called with sentMemo held. Two generations, as scrubMemo
// keeps: when the newer is full it becomes the older.
func sentAdd(k sentKey, pl []sentPlace) bool {
	if sentMemo.cur.texts == nil || len(sentMemo.cur.texts) >= sentEntries {
		sentMemo.old, sentMemo.cur = sentMemo.cur, sentGen{texts: make(map[sentKey]uint32)}
	}
	return sentMemo.cur.put(k, pl)
}

// resetSent forgets the texts sent (a test starts from nothing).
func resetSent() {
	sentMemo.Lock()
	defer sentMemo.Unlock()
	sentMemo.cur, sentMemo.old = sentGen{}, sentGen{}
	sentFile.Lock()
	sentFile.fresh, sentFile.lost = nil, true // the file is written whole, without what was let go of
	sentFile.Unlock()
	resetKept()
}
