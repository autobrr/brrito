// Package secret makes the values an instance keeps from everyone but root,
// such as the password of an app's web UI, and the forms an app takes them
// in. It also reads and writes the file the values are kept in.
package secret

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // The hash is Deluge's to choose: its web UI checks a password against no other.
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"

	"golang.org/x/crypto/bcrypt"
)

// SchemaVersion is the format of the secrets file this brrito writes. A file
// with a higher one came from a newer brrito and is refused, not guessed at.
const SchemaVersion = 1

// Form is what a template gets of a secret.
type Form string

const (
	// FormPlain is the value itself.
	FormPlain Form = "plain"
	// FormQBittorrentPBKDF2 is the hash qBittorrent keeps of its web UI
	// password in WebUI\Password_PBKDF2: base64 of the salt and of the key,
	// with a colon between.
	FormQBittorrentPBKDF2 Form = "qbittorrent-pbkdf2"
	// FormBcrypt is a bcrypt hash, which nginx and Apache check a basic auth
	// password against.
	FormBcrypt Form = "bcrypt"
	// FormDelugeSHA1 is the hash Deluge's web UI keeps of its password as
	// pwd_sha1: the SHA-1 of pwd_salt and the password, in hex. A template
	// gets one string of a secret, so this is the hash for an empty
	// pwd_salt, which the template writes beside it. Deluge makes a salt of
	// its own when the password is changed in the web UI.
	FormDelugeSHA1 Form = "deluge-sha1"
)

// What qBittorrent 5 takes for its PBKDF2-HMAC-SHA512, as its own
// Utils::Password::PBKDF2 writes it.
const (
	qbittorrentSaltSize   = 16
	qbittorrentIterations = 100_000
	qbittorrentKeySize    = 64
)

func (f Form) String() string {
	return string(f)
}

// forms are the forms brrito can make, in the order a message names them.
var forms = []Form{FormPlain, FormQBittorrentPBKDF2, FormBcrypt, FormDelugeSHA1}

// Forms returns every form brrito can make. Validate refuses any other, and
// the JSON Schema of a recipe lists these.
func Forms() []Form {
	return slices.Clone(forms)
}

// Validate refuses a form this brrito cannot make.
func (f Form) Validate() error {
	if slices.Contains(forms, f) {
		return nil
	}

	names := make([]string, len(forms))
	for n, form := range forms {
		names[n] = string(form)
	}

	return errors.New("unknown form '%s': must be %s or %s", f, strings.Join(names[:len(names)-1], ", "), names[len(names)-1])
}

// DefaultLength is how many characters Generate makes for a recipe that names
// no length: 26 letters and digits of base32, which hold 130 random bits.
const DefaultLength = 26

// MaxLength bounds the length a recipe can name. A value ends up in config
// files and on a terminal, and 128 characters of base32 hold 640 bits.
const MaxLength = 128

// MaxBcryptLength is the most of a value a bcrypt hash takes. A longer one is
// refused rather than cut.
const MaxBcryptLength = 72

// Generate returns a new value of length letters and digits of base32, each
// of which holds 5 random bits. The length is at least 1, which a recipe's
// validation holds it to.
func Generate(length int) string {
	var b strings.Builder

	for b.Len() < length {
		b.WriteString(rand.Text())
	}

	return b.String()[:length]
}

// Secret is one value an instance keeps, with the form its templates get.
type Secret struct {
	Value string `json:"value"`
	Form  Form   `json:"form"`
	// Derived is the form of a hashed secret. It is kept, so that its salt
	// stays and a template renders to the same file each time. A plain
	// secret has none.
	Derived string `json:"derived,omitzero"`
}

// New derives the form of a value. A hash takes a new salt on each call.
func New(form Form, value string) (Secret, error) {
	s := Secret{Value: value, Form: form}

	switch form {
	case FormPlain:
	case FormQBittorrentPBKDF2:
		salt := make([]byte, qbittorrentSaltSize)
		_, _ = rand.Read(salt) // It never returns an error.

		key, err := qbittorrentKey(value, salt)
		if err != nil {
			return Secret{}, err
		}

		s.Derived = base64.StdEncoding.EncodeToString(salt) + ":" + base64.StdEncoding.EncodeToString(key)
	case FormBcrypt:
		hash, err := bcrypt.GenerateFromPassword([]byte(value), bcrypt.DefaultCost)
		if err != nil {
			// The one error a value can lead to is its length, and the
			// message of x/crypto says no more than that.
			if errors.Is(err, bcrypt.ErrPasswordTooLong) {
				return Secret{}, errors.New("a bcrypt hash takes at most %d bytes of a value, and this one has %d", MaxBcryptLength, len(value))
			}

			return Secret{}, errors.Wrap(err, "could not hash value with bcrypt")
		}

		s.Derived = string(hash)
	case FormDelugeSHA1:
		s.Derived = delugeHash(value)
	default:
		return Secret{}, form.Validate()
	}

	return s, nil
}

// delugeHash is what Deluge's web UI computes of a password it is given,
// with an empty salt: the hex of the SHA-1 of the password's UTF-8 bytes.
func delugeHash(value string) string {
	sum := sha1.Sum([]byte(value)) //nolint:gosec // As the import says: Deluge's choice.

	return hex.EncodeToString(sum[:])
}

func qbittorrentKey(value string, salt []byte) ([]byte, error) {
	key, err := pbkdf2.Key(sha512.New, value, salt, qbittorrentIterations, qbittorrentKeySize)
	if err != nil {
		return nil, errors.Wrap(err, "could not hash value with PBKDF2")
	}

	return key, nil
}

// Valid reports whether Derived is the form of Value. It is unless someone
// changed the one and not the other. A hash is checked the way the app checks
// a password against it, so one the app takes is valid.
func (s Secret) Valid() bool {
	switch s.Form {
	case FormPlain:
		return s.Derived == ""
	case FormQBittorrentPBKDF2:
		// Without a colon the key is empty, and no key matches that.
		encodedSalt, encodedKey, _ := strings.Cut(s.Derived, ":")

		salt, err := base64.StdEncoding.DecodeString(encodedSalt)
		if err != nil {
			return false
		}

		want, err := base64.StdEncoding.DecodeString(encodedKey)
		if err != nil {
			return false
		}

		key, err := qbittorrentKey(s.Value, salt)

		return err == nil && subtle.ConstantTimeCompare(key, want) == 1
	case FormBcrypt:
		return bcrypt.CompareHashAndPassword([]byte(s.Derived), []byte(s.Value)) == nil
	case FormDelugeSHA1:
		return subtle.ConstantTimeCompare([]byte(delugeHash(s.Value)), []byte(s.Derived)) == 1
	default:
		return false
	}
}

// Rendered is what a template gets of the secret.
func (s Secret) Rendered() string {
	if s.Form == FormPlain {
		return s.Value
	}

	return s.Derived
}

type file struct {
	Schema  int               `json:"schema"`
	Secrets map[string]Secret `json:"secrets"`
}

// Encode returns the file that keeps secrets. The same secrets give the same
// bytes, so the file shows no change while they stay as they are.
func Encode(secrets map[string]Secret) ([]byte, error) {
	data, err := json.Marshal(file{Schema: SchemaVersion, Secrets: secrets}, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return nil, errors.Wrap(err, "could not encode secrets")
	}

	return append(data, '\n'), nil
}

// Decode reads the file that keeps secrets. An error may name a secret, and
// never holds its value or its hash.
func Decode(data []byte) (map[string]Secret, error) {
	// The schema number is read on its own first, as for state: a newer brrito
	// may give the other fields another shape.
	var header struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return nil, errors.New("could not parse secrets: not a JSON object with a schema")
	}

	if header.Schema < 1 {
		return nil, errors.New("could not read secrets: no schema version")
	}

	if header.Schema > SchemaVersion {
		return nil, errors.New("could not read secrets: schema %d is newer than this brrito, which reads up to %d", header.Schema, SchemaVersion)
	}

	// A decode error quotes the part of the file it stopped at, which may be
	// a value, so it is left out.
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, errors.New("could not parse secrets: the file is not as brrito writes it")
	}

	for name, s := range f.Secrets {
		if err := s.Form.Validate(); err != nil {
			return nil, errors.Wrap(err, "could not read secret '%s'", name)
		}
	}

	return f.Secrets, nil
}
