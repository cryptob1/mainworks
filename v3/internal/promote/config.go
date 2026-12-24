package promote

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

var (
	// Revision is one exact full Git commit ID.
	Revision = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	label    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,62}[A-Za-z0-9])?$`)
	nonce    = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
	hex64    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

const (
	// Scope names what a signed decision approves. A signature over any
	// other message, or for another scope, approves nothing here.
	Scope        = "mainworks-production-decision/v1"
	decisionAge  = 24 * time.Hour
	decisionSkew = 5 * time.Minute
	maxDecision  = 65536
	maxWords     = 2000
)

// Config is the operator's production promotion file. It is not project
// policy: staging gates and the project binding never change with it.
// Production stays disabled until the operator sets Enabled. Every adapter,
// including Rollback, is required, and there is no way to promote without
// an independently verified production revision.
type Config struct {
	Enabled  bool `json:",omitempty"`
	Project  string
	Repo     string
	Target   string
	Owners   []string
	Relays   map[string]RelayKey
	Deploy   string
	Observe  string
	Rollback string
	Seconds  int
}

// RelayKey pins one authorized relay's Ed25519 public verification key.
// The operator enrolls it only after the owner authorizes the relay and
// the fingerprint is confirmed through an independent channel. The private
// signing key never leaves the relay, and a key supplied with a request is
// never trusted.
type RelayKey struct {
	PublicKey   string // 32 bytes in lowercase hex
	Fingerprint string // lowercase hex SHA-256 of the raw public key
}

// Fingerprint is the lowercase hex SHA-256 of a raw Ed25519 public key.
func Fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}

func (k RelayKey) verifier() (ed25519.PublicKey, error) {
	raw, err := hex.DecodeString(k.PublicKey)
	if err != nil || len(raw) != ed25519.PublicKeySize || strings.ToLower(k.PublicKey) != k.PublicKey {
		return nil, errors.New("a relay PublicKey must be 32 bytes in lowercase hex")
	}
	if !hex64.MatchString(k.Fingerprint) || Fingerprint(raw) != k.Fingerprint {
		return nil, errors.New("the relay Fingerprint does not match its PublicKey; re-verify the enrollment")
	}
	return ed25519.PublicKey(raw), nil
}

// LoadConfig reads and validates the promotion file at an absolute path.
func LoadConfig(path string) (Config, error) {
	var c Config
	if !filepath.IsAbs(path) {
		return c, errors.New("MW_PROMOTION must be an absolute path")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return c, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return c, errors.New("the promotion file must be a regular file that only its owner can write")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err = strict(data, &c); err != nil {
		return c, fmt.Errorf("promotion file: %w", err)
	}
	return c, c.Validate()
}

// Validate rejects incomplete or ambiguous configuration.
func (c Config) Validate() error {
	if !label.MatchString(c.Project) || !label.MatchString(c.Target) {
		return errors.New("Project and Target must be short plain names")
	}
	if !filepath.IsAbs(c.Repo) {
		return errors.New("Repo must be the project's absolute bare repository")
	}
	if len(c.Owners) == 0 {
		return errors.New("name at least one owner (docs/promotion.md)")
	}
	if c.Enabled && len(c.Relays) == 0 {
		return errors.New("cannot enable production promotion without an enrolled relay; enroll a relay only after the owner authorizes it (docs/promotion.md)")
	}
	for i, owner := range c.Owners {
		if !label.MatchString(owner) || slices.Contains(c.Owners[:i], owner) {
			return errors.New("Owners must be distinct plain names")
		}
	}
	for alias, key := range c.Relays {
		if !label.MatchString(alias) || slices.Contains(c.Owners, alias) {
			return errors.New("each relay needs a plain name distinct from every owner")
		}
		if _, err := key.verifier(); err != nil {
			return fmt.Errorf("relay %s: %w", alias, err)
		}
	}
	if strings.TrimSpace(c.Deploy) == "" || strings.TrimSpace(c.Observe) == "" || strings.TrimSpace(c.Rollback) == "" {
		return errors.New("the Deploy, Observe and Rollback production adapters are required")
	}
	if c.Seconds < 1 || c.Seconds > 3600 {
		return errors.New("Seconds must be between 1 and 3600")
	}
	return nil
}

func strict(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("unexpected trailing data")
	}
	return nil
}

// Decision is one owner decision as relayed. The relay signs the exact
// bytes of the decision object with its own Ed25519 key. Words holds the
// owner's own decision text, kept beside who decided and who relayed it.
type Decision struct {
	Scope     string    `json:"scope"`
	Kind      string    `json:"kind"` // promote or baseline
	Project   string    `json:"project"`
	Target    string    `json:"target"`
	Revision  string    `json:"revision"`
	DecidedBy string    `json:"decided_by"`
	RelayedBy string    `json:"relayed_by"`
	Words     string    `json:"words"`
	Nonce     string    `json:"nonce"`
	At        time.Time `json:"at"`
	// Fingerprint is the pinned key that verified the signature. It is set
	// by Authenticate and never read from the request.
	Fingerprint string `json:"-"`
}

// Envelope carries the exact decision bytes and the relay's Ed25519
// signature over them in standard base64. It carries no key: only the
// operator's pinned key verifies it.
type Envelope struct {
	Decision  json.RawMessage `json:"decision"`
	Signature string          `json:"signature"`
}

// Sign produces an envelope the way an authorized relay does.
func Sign(d Decision, key ed25519.PrivateKey) ([]byte, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	return seal(raw, key)
}

func seal(raw []byte, key ed25519.PrivateKey) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	err := enc.Encode(Envelope{Decision: raw, Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, raw))})
	return bytes.TrimSpace(out.Bytes()), err
}

// GenerateRelayKey creates a new Ed25519 signing key for the relay at a new
// path (mode 0600, never overwritten) and returns the public key and its
// fingerprint for enrollment. Run it only on the relay, and only after the
// owner authorizes onboarding that relay.
func GenerateRelayKey(path string) (string, string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return "", "", err
	}
	_, err = fmt.Fprintln(f, hex.EncodeToString(priv.Seed()))
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(path)
		return "", "", err
	}
	return hex.EncodeToString(pub), Fingerprint(pub), nil
}

// SignFile signs a decision with the relay key stored at path. The decision
// must be a well-formed decision object. It is compacted before signing so
// the envelope carries exactly the signed bytes.
func SignFile(path string, decision []byte) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("the relay key must be a private regular file (mode 0600)")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the relay key file does not hold an Ed25519 seed in hex")
	}
	var d Decision
	if err = strict(decision, &d); err != nil {
		return nil, fmt.Errorf("decision: %w", err)
	}
	if d.Scope != Scope {
		return nil, fmt.Errorf("decision scope must be %q", Scope)
	}
	var raw bytes.Buffer
	if err = json.Compact(&raw, bytes.TrimSpace(decision)); err != nil {
		return nil, err
	}
	return seal(raw.Bytes(), ed25519.NewKeyFromSeed(seed))
}

// Authenticate accepts only a decision signed by the pinned key of a
// configured relay, made by a configured owner, for this project, target
// and scope, naming one exact revision within the accepted time window.
// Anything else, including a key carried by the request, is untrusted.
func Authenticate(c Config, data []byte, now time.Time) (Decision, error) {
	if len(c.Relays) == 0 {
		return Decision{}, ErrNoRelays
	}
	var e Envelope
	if len(data) > maxDecision || strict(data, &e) != nil || len(e.Decision) == 0 {
		return Decision{}, errors.New(`expected {"decision":{...},"signature":"BASE64"} from an authorized relay`)
	}
	var claimed struct {
		RelayedBy string `json:"relayed_by"`
	}
	if err := json.Unmarshal(e.Decision, &claimed); err != nil {
		return Decision{}, errors.New("malformed decision")
	}
	pinned, ok := c.Relays[claimed.RelayedBy]
	if !ok {
		return Decision{}, errors.New("the decision was not relayed by an enrolled relay")
	}
	key, err := pinned.verifier()
	if err != nil {
		return Decision{}, err
	}
	sig, err := base64.StdEncoding.DecodeString(e.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(key, e.Decision, sig) {
		return Decision{}, errors.New("decision authentication failed: the relay signature does not verify with the pinned key")
	}
	var d Decision
	if err = strict(e.Decision, &d); err != nil {
		return Decision{}, fmt.Errorf("decision: %w", err)
	}
	switch {
	case d.Scope != Scope:
		err = fmt.Errorf("decision scope must be %q", Scope)
	case d.Kind != "promote" && d.Kind != "baseline":
		err = fmt.Errorf("unsupported decision kind %q", d.Kind)
	case d.RelayedBy != claimed.RelayedBy:
		err = errors.New("ambiguous relay")
	case d.Project != c.Project || d.Target != c.Target:
		err = fmt.Errorf("decision is for %s/%s, not %s/%s", d.Project, d.Target, c.Project, c.Target)
	case !Revision.MatchString(d.Revision):
		err = errors.New("decision must name one exact full revision")
	case !slices.Contains(c.Owners, d.DecidedBy):
		err = fmt.Errorf("%q is not a configured owner; only an owner decision approves production", d.DecidedBy)
	case strings.TrimSpace(d.Words) == "" || len(d.Words) > maxWords:
		err = errors.New("decision must carry the owner's own words, at most 2000 bytes")
	case !nonce.MatchString(d.Nonce):
		err = errors.New("decision needs a unique nonce of 16 to 128 letters, digits, - or _")
	case d.At.IsZero() || now.Sub(d.At) > decisionAge || d.At.Sub(now) > decisionSkew:
		err = errors.New("decision time is outside the accepted window")
	}
	if err != nil {
		return Decision{}, err
	}
	d.Fingerprint = pinned.Fingerprint
	return d, nil
}
