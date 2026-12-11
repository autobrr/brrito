package desired

import (
	"testing"

	"github.com/autobrr/bale/internal/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testFile = `
schema = 1

[[instance]]
recipe = "autobrr"
owner  = "ze0s"

[[instance]]
recipe  = "qbittorrent"
owner   = "ze0s"
name    = "qbittorrent2"
version = "5.3.0"
set     = { port = 8081, libtorrent = "1.2", ssl = true }

[[instance]]
recipe = "qbittorrent"
owner  = "anna"
url    = "https://example.com/qbittorrent-nox"
sha256 = "abc"
`

func TestParse(t *testing.T) {
	f, err := Parse("bale.toml", []byte(testFile))
	require.NoError(t, err)

	assert.Equal(t, []Instance{
		{Recipe: "autobrr", Owner: "ze0s"},
		{
			Recipe: "qbittorrent", Owner: "ze0s", Name: "qbittorrent2", Version: "5.3.0",
			Set: map[string]string{"port": "8081", "libtorrent": "1.2", "ssl": "true"},
		},
		{Recipe: "qbittorrent", Owner: "anna", URL: "https://example.com/qbittorrent-nox", SHA256: "abc"},
	}, f.Instances)

	// A name defaults to the recipe's.
	assert.Equal(t, state.Key{Owner: "ze0s", Name: "autobrr"}, f.Instances[0].Key())
	assert.Equal(t, state.Key{Owner: "ze0s", Name: "qbittorrent2"}, f.Instances[1].Key())
}

func TestParse_Empty(t *testing.T) {
	f, err := Parse("bale.toml", []byte("schema = 1\n"))
	require.NoError(t, err)
	assert.Empty(t, f.Instances)
}

func TestParse_Errors(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "no_schema", data: "", want: "bale.toml has schema 0, and this bale reads 1"},
		{name: "newer_schema", data: "schema = 2", want: "bale.toml has schema 2, and this bale reads 1"},
		{name: "syntax", data: "schema = 1\n[[instance]\n", want: "could not parse bale.toml"},
		{name: "unknown_key", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nport = 7474\n", want: "could not parse bale.toml: unknown key"},
		{name: "set_float", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nset = { port = 74.74 }\n", want: "invalid instance 1 in bale.toml: set port must be a string, a whole number or a boolean"},
		{name: "set_array", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nset = { port = [1] }\n", want: "set port must be a string"},
		{name: "set_no_name", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nset = { \"\" = 1 }\n", want: "invalid instance 1: a value is set with no name"},
		{name: "no_recipe", data: "schema = 1\n[[instance]]\nowner = \"ze0s\"\n", want: "invalid bale.toml: invalid instance 1: no recipe"},
		{name: "no_owner", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\n", want: "invalid instance 1: no owner"},
		{name: "bad_owner", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"../root\"\n", want: "invalid instance owner '../root'"},
		{name: "bad_name", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nname = \"Autobrr\"\n", want: "invalid instance name 'Autobrr'"},
		{name: "sha256_alone", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nsha256 = \"abc\"\n", want: "a sha256 pins the build at a url, and no url was given"},
		{
			// The engine uses a name once on a machine, whoever owns it.
			name: "name_twice",
			data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"anna\"\n",
			want: "invalid bale.toml: two instances are named autobrr",
		},
		{
			name: "name_twice_by_default",
			data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\n[[instance]]\nrecipe = \"radarr\"\nowner = \"ze0s\"\nname = \"autobrr\"\n",
			want: "two instances are named autobrr",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse("bale.toml", []byte(tt.data))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestEncode(t *testing.T) {
	f := &File{Instances: []Instance{
		{Recipe: "autobrr", Owner: "ze0s"},
		{
			Recipe: "qbittorrent", Owner: "ze0s", Name: "qbittorrent2", Version: "5.3.0",
			// A value that reads back as the same number or boolean is
			// written as one. The others stay strings.
			Set: map[string]string{"port": "8081", "ssl": "true", "zero": "0123", "host": "127.0.0.1", "big": "99999999999999999999", "minus": "-1"},
		},
	}}

	data, err := f.Encode()
	require.NoError(t, err)

	assert.Equal(t, header+`schema = 1

[[instance]]
recipe = 'autobrr'
owner = 'ze0s'

[[instance]]
recipe = 'qbittorrent'
owner = 'ze0s'
name = 'qbittorrent2'
version = '5.3.0'

[instance.set]
big = '99999999999999999999'
host = '127.0.0.1'
minus = -1
port = 8081
ssl = true
zero = '0123'
`, string(data))

	// What bale writes, it reads back as it was.
	back, err := Parse("bale.toml", data)
	require.NoError(t, err)
	assert.Equal(t, f, back)
}

func TestEncode_Empty(t *testing.T) {
	data, err := (&File{}).Encode()
	require.NoError(t, err)

	back, err := Parse("bale.toml", data)
	require.NoError(t, err)
	assert.Empty(t, back.Instances)
}

func TestFile_Ask(t *testing.T) {
	custom := Instance{Recipe: "qbittorrent", Owner: "ze0s", Version: "own", URL: "/root/qbittorrent-nox", SHA256: "abc", Set: map[string]string{"port": "8080"}}

	tests := []struct {
		name  string
		entry *Instance
		asked Instance
		want  Instance
	}{
		{
			name:  "new",
			asked: Instance{Recipe: "autobrr", Owner: "ze0s", Set: map[string]string{"port": "7475"}},
			want:  Instance{Recipe: "autobrr", Owner: "ze0s", Set: map[string]string{"port": "7475"}},
		},
		{
			// An entry names the instance only when the recipe's name is not
			// its name.
			name:  "new_named_as_recipe",
			asked: Instance{Recipe: "autobrr", Owner: "ze0s", Name: "autobrr"},
			want:  Instance{Recipe: "autobrr", Owner: "ze0s"},
		},
		{
			name:  "nothing_asked_keeps_all",
			entry: &custom,
			asked: Instance{Recipe: "qbittorrent", Owner: "ze0s"},
			want:  custom,
		},
		{
			name:  "set_adds_to_values",
			entry: &custom,
			asked: Instance{Recipe: "qbittorrent", Owner: "ze0s", Set: map[string]string{"port": "9090", "libtorrent": "1.2"}},
			want:  Instance{Recipe: "qbittorrent", Owner: "ze0s", Version: "own", URL: "/root/qbittorrent-nox", SHA256: "abc", Set: map[string]string{"port": "9090", "libtorrent": "1.2"}},
		},
		{
			name:  "version_moves_off_custom_build",
			entry: &custom,
			asked: Instance{Recipe: "qbittorrent", Owner: "ze0s", Version: "5.3.1"},
			want:  Instance{Recipe: "qbittorrent", Owner: "ze0s", Version: "5.3.1", Set: map[string]string{"port": "8080"}},
		},
		{
			// A url without a version names the build as bale install does:
			// the engine keeps the name the instance's custom build has.
			name:  "url_replaces_build",
			entry: &custom,
			asked: Instance{Recipe: "qbittorrent", Owner: "ze0s", URL: "https://example.com/qbittorrent-nox", SHA256: "def"},
			want:  Instance{Recipe: "qbittorrent", Owner: "ze0s", URL: "https://example.com/qbittorrent-nox", SHA256: "def", Set: map[string]string{"port": "8080"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &File{}
			if tt.entry != nil {
				f.Instances = append(f.Instances, *tt.entry)
			}

			got, err := f.Ask(tt.asked)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)

			require.Len(t, f.Instances, 1)
			assert.Equal(t, tt.want, f.Instances[0])
		})
	}

	// The entry that was asked about is a new value, and the one before it
	// is left as it was, so a caller can put it back.
	assert.Equal(t, map[string]string{"port": "8080"}, custom.Set)
}

func TestFile_Ask_Errors(t *testing.T) {
	f := &File{Instances: []Instance{{Recipe: "autobrr", Owner: "ze0s"}}}

	_, err := f.Ask(Instance{Recipe: "radarr", Owner: "ze0s", Name: "autobrr"})
	require.EqualError(t, err, "instance ze0s/autobrr is autobrr, not radarr")

	_, err = f.Ask(Instance{Recipe: "autobrr", Owner: "ze0s", SHA256: "abc"})
	require.EqualError(t, err, "a sha256 pins the build at a url, and no url was given")

	_, err = f.Ask(Instance{Recipe: "autobrr", Owner: "../root"})
	require.ErrorContains(t, err, "invalid instance owner")

	assert.Equal(t, []Instance{{Recipe: "autobrr", Owner: "ze0s"}}, f.Instances)
}

func TestFile_Equal(t *testing.T) {
	a := &File{Instances: []Instance{{Recipe: "autobrr", Owner: "ze0s", Set: map[string]string{"port": "7474"}}}}
	b := &File{Instances: []Instance{{Recipe: "autobrr", Owner: "ze0s", Set: map[string]string{"port": "7474"}}}}
	assert.True(t, a.Equal(b))

	b.Instances[0].Set["port"] = "7475"
	assert.False(t, a.Equal(b))

	assert.False(t, a.Equal(&File{}))
	assert.False(t, Instance{Recipe: "a", Owner: "o"}.Equal(Instance{Recipe: "a", Owner: "o", Version: "1"}))
}

func TestFile_Delete(t *testing.T) {
	f := &File{Instances: []Instance{
		{Recipe: "autobrr", Owner: "ze0s"},
		{Recipe: "autobrr", Owner: "ze0s", Name: "autobrr2"},
	}}

	assert.False(t, f.Delete(state.Key{Owner: "anna", Name: "autobrr"}))
	assert.True(t, f.Delete(state.Key{Owner: "ze0s", Name: "autobrr"}))
	assert.Equal(t, []Instance{{Recipe: "autobrr", Owner: "ze0s", Name: "autobrr2"}}, f.Instances)

	_, ok := f.Find(state.Key{Owner: "ze0s", Name: "autobrr2"})
	assert.True(t, ok)
}

func TestFromState(t *testing.T) {
	f := FromState([]state.Instance{
		{
			Owner: "ze0s", Name: "autobrr",
			Recipe: "autobrr", Version: "1.50.0",
			Inputs: map[string]string{"port": "7474", "host": "127.0.0.1"},
		},
		{
			Owner: "ze0s", Name: "qbittorrent2",
			Recipe: "qbittorrent", Version: "own",
			Inputs:   map[string]string{"port": "8081"},
			Variants: map[string]string{"libtorrent": "1.2"},
			URL:      "/root/qbittorrent-nox", SHA256: "abc",
		},
		{
			Owner: "ze0s", Name: "bare",
			Recipe: "bare", Version: "1.0.0",
		},
	})

	assert.Equal(t, []Instance{
		{Recipe: "autobrr", Owner: "ze0s", Version: "1.50.0", Set: map[string]string{"port": "7474", "host": "127.0.0.1"}},
		{
			Recipe: "qbittorrent", Owner: "ze0s", Name: "qbittorrent2", Version: "own",
			URL: "/root/qbittorrent-nox", SHA256: "abc",
			Set: map[string]string{"port": "8081", "libtorrent": "1.2"},
		},
		{Recipe: "bare", Owner: "ze0s", Version: "1.0.0"},
	}, f.Instances)

	require.NoError(t, f.Validate())
}
