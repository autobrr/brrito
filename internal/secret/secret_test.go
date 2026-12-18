package secret

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerate(t *testing.T) {
	first, second := Generate(DefaultLength), Generate(DefaultLength)

	assert.Regexp(t, `^[A-Z2-7]{26}$`, first)
	assert.NotEqual(t, first, second)

	// A length past what one call of rand.Text gives takes several, and is
	// cut to the length asked for.
	for _, length := range []int{27, 52, 53, 64, MaxBcryptLength, MaxLength} {
		assert.Regexp(t, `^[A-Z2-7]+$`, Generate(length), "length %d", length)
		assert.Len(t, Generate(length), length)
	}

	// Each call of rand.Text adds its own random characters, and does not
	// repeat the first.
	long := Generate(2 * DefaultLength)
	assert.NotEqual(t, long[:DefaultLength], long[DefaultLength:])
}

func TestForm_Validate(t *testing.T) {
	for _, form := range []Form{FormPlain, FormQBittorrentPBKDF2, FormBcrypt, FormDelugeSHA1} {
		require.NoError(t, form.Validate())
	}

	require.EqualError(t, Form("md5").Validate(), "unknown form 'md5': must be plain, qbittorrent-pbkdf2, bcrypt or deluge-sha1")
	require.EqualError(t, Form("").Validate(), "unknown form '': must be plain, qbittorrent-pbkdf2, bcrypt or deluge-sha1")
}

func TestNew_Plain(t *testing.T) {
	s, err := New(FormPlain, "hunter2")
	require.NoError(t, err)

	assert.Equal(t, Secret{Value: "hunter2", Form: FormPlain}, s)
	assert.Equal(t, "hunter2", s.Rendered())
	assert.True(t, s.Valid())

	s.Derived = "hunter2"
	assert.False(t, s.Valid(), "a plain secret has no hash")
}

func TestNew_QBittorrentPBKDF2(t *testing.T) {
	s, err := New(FormQBittorrentPBKDF2, "hunter2")
	require.NoError(t, err)

	assert.Equal(t, s.Derived, s.Rendered())
	assert.True(t, s.Valid())

	salt, key, ok := strings.Cut(s.Derived, ":")
	require.True(t, ok)

	for part, size := range map[string]int{salt: 16, key: 64} {
		raw, err := base64.StdEncoding.DecodeString(part)
		require.NoError(t, err)
		assert.Len(t, raw, size)
	}

	// Each hash takes a salt of its own.
	again, err := New(FormQBittorrentPBKDF2, "hunter2")
	require.NoError(t, err)
	assert.NotEqual(t, s.Derived, again.Derived)

	other := s
	other.Value = "hunter3"
	assert.False(t, other.Valid())
}

func TestSecret_Valid(t *testing.T) {
	tests := []struct {
		name   string
		secret Secret
		want   bool
	}{
		{
			// The hash of adminadmin that older qBittorrent releases came
			// with, made by qBittorrent and not by brrito.
			name: "qbittorrent_default",
			secret: Secret{
				Value:   "adminadmin",
				Form:    FormQBittorrentPBKDF2,
				Derived: "ARQ77eY1NUZaQsuDHbIMCA==:0WMRkYTUWVT9wVvdDtHAjU9b3b7uB8NR1Gur2hmQCvCDpm39Q+PsJRJPaCU51dEiz+dTzh8qbPsL8WkFljQYFQ==",
			},
			want: true,
		},
		{
			name: "qbittorrent_wrong_value",
			secret: Secret{
				Value:   "adminadmim",
				Form:    FormQBittorrentPBKDF2,
				Derived: "ARQ77eY1NUZaQsuDHbIMCA==:0WMRkYTUWVT9wVvdDtHAjU9b3b7uB8NR1Gur2hmQCvCDpm39Q+PsJRJPaCU51dEiz+dTzh8qbPsL8WkFljQYFQ==",
			},
		},
		{
			name:   "qbittorrent_no_colon",
			secret: Secret{Value: "adminadmin", Form: FormQBittorrentPBKDF2, Derived: "ARQ77eY1NUZaQsuDHbIMCA=="},
		},
		{
			name:   "qbittorrent_three_parts",
			secret: Secret{Value: "adminadmin", Form: FormQBittorrentPBKDF2, Derived: "ARQ77eY1NUZaQsuDHbIMCA==:0WMRkYTUWVT9wVvdDtHAjU9b3b7uB8NR1Gur2hmQCvCDpm39Q+PsJRJPaCU51dEiz+dTzh8qbPsL8WkFljQYFQ==:x"},
		},
		{
			name:   "qbittorrent_salt_not_base64",
			secret: Secret{Value: "adminadmin", Form: FormQBittorrentPBKDF2, Derived: "ARQ77eY1NUZaQsuDHbIMC!==:0WMRkYTUWVT9wVvdDtHAjU9b3b7uB8NR1Gur2hmQCvCDpm39Q+PsJRJPaCU51dEiz+dTzh8qbPsL8WkFljQYFQ=="},
		},
		{
			name:   "qbittorrent_key_not_base64",
			secret: Secret{Value: "adminadmin", Form: FormQBittorrentPBKDF2, Derived: "ARQ77eY1NUZaQsuDHbIMCA==:0WMRkYTUWVT9wVvdDtHAjU9b3b7uB8NR1Gur2hmQCvCDpm39Q+PsJRJPaCU51dEiz+dTzh8qbPsL8WkFljQYF!=="},
		},
		{
			// Made by Apache's htpasswd -B, which writes $2y$.
			name:   "bcrypt_htpasswd",
			secret: Secret{Value: "hunter2", Form: FormBcrypt, Derived: "$2y$04$gAwPh7btXk6AVosW/IoZd..aNwI0Yh5by9XQHbpKrt/lJAkvUnLpG"},
			want:   true,
		},
		{
			name:   "bcrypt_wrong_value",
			secret: Secret{Value: "hunter3", Form: FormBcrypt, Derived: "$2y$04$gAwPh7btXk6AVosW/IoZd..aNwI0Yh5by9XQHbpKrt/lJAkvUnLpG"},
		},
		{
			name:   "unknown_form",
			secret: Secret{Value: "hunter2", Form: "md5"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.secret.Valid())
		})
	}
}

func TestNew_Bcrypt(t *testing.T) {
	s, err := New(FormBcrypt, "hunter2")
	require.NoError(t, err)

	assert.Equal(t, s.Derived, s.Rendered())
	assert.True(t, strings.HasPrefix(s.Derived, "$2a$10$"), s.Derived)
	assert.True(t, s.Valid())

	// bcrypt reads 72 bytes and no more, so a longer value would share its
	// hash with every value that starts the same.
	_, err = New(FormBcrypt, strings.Repeat("x", 72))
	require.NoError(t, err)

	_, err = New(FormBcrypt, strings.Repeat("x", 73))
	require.EqualError(t, err, "a bcrypt hash takes at most 72 bytes of a value, and this one has 73")
}

// The hash is the one Deluge's own check accepts with an empty pwd_salt:
// hashlib.sha1("".encode() + "hunter2".encode()).hexdigest().
func TestNew_DelugeSHA1(t *testing.T) {
	s, err := New(FormDelugeSHA1, "hunter2")
	require.NoError(t, err)

	assert.Equal(t, "f3bbbd66a63d4bf1747940578ec3d0103530e21d", s.Derived)
	assert.Equal(t, s.Derived, s.Rendered())
	assert.True(t, s.Valid())

	// It has no salt of brrito's, so the same value gives the same file.
	again, err := New(FormDelugeSHA1, "hunter2")
	require.NoError(t, err)
	assert.Equal(t, s, again)

	other, err := New(FormDelugeSHA1, "pässword")
	require.NoError(t, err)
	assert.Equal(t, "23b74494475f5f874980b7676d511e23d886da64", other.Derived)

	s.Value = "hunter3"
	assert.False(t, s.Valid())
}

func TestNew_UnknownForm(t *testing.T) {
	_, err := New("md5", "hunter2")
	require.EqualError(t, err, "unknown form 'md5': must be plain, qbittorrent-pbkdf2, bcrypt or deluge-sha1")
}

func TestEncode(t *testing.T) {
	secrets := map[string]Secret{
		"token":    {Value: "b", Form: FormPlain},
		"password": {Value: "a", Form: FormQBittorrentPBKDF2, Derived: "c2FsdA==:a2V5"},
	}

	for name := range 8 {
		secrets[string(rune('c'+name))] = Secret{Value: "x", Form: FormPlain}
	}

	data, err := Encode(secrets)
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(string(data), "{\n  \"schema\": 1,\n"), "%s", data)
	assert.True(t, strings.HasSuffix(string(data), "}\n"), "%s", data)

	got, err := Decode(data)
	require.NoError(t, err)
	assert.Equal(t, secrets, got)

	// A plain secret has no hash to write.
	assert.NotContains(t, string(data), `"derived": ""`)

	// The same secrets are the same file, whatever order the map gives them in.
	for range 20 {
		again, err := Encode(secrets)
		require.NoError(t, err)
		require.Equal(t, data, again)
	}
}

func TestDecode(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		want    map[string]Secret
		wantErr string
	}{
		{
			name: "none",
			data: `{"schema": 1, "secrets": {}}`,
			want: map[string]Secret{},
		},
		{
			name:    "not_json",
			data:    `hunter2`,
			wantErr: "could not parse secrets: not a JSON object with a schema",
		},
		{
			name:    "no_schema",
			data:    `{"secrets": {"x": {"value": "hunter2", "form": "plain"}}}`,
			wantErr: "could not read secrets: no schema version",
		},
		{
			name:    "newer_schema",
			data:    `{"schema": 2, "secrets": {"x": {"value": "hunter2", "form": "plain"}}}`,
			wantErr: "could not read secrets: schema 2 is newer than this brrito, which reads up to 1",
		},
		{
			name:    "wrong_shape",
			data:    `{"schema": 1, "secrets": {"x": "hunter2"}}`,
			wantErr: "could not parse secrets: the file is not as brrito writes it",
		},
		{
			name:    "unknown_form",
			data:    `{"schema": 1, "secrets": {"x": {"value": "hunter2", "form": "md5"}}}`,
			wantErr: "could not read secret 'x': unknown form 'md5': must be plain, qbittorrent-pbkdf2, bcrypt or deluge-sha1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Decode([]byte(tt.data))
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				assert.NotContains(t, err.Error(), "hunter2")

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
