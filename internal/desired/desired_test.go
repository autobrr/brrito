package desired

import (
	"slices"
	"testing"

	"github.com/autobrr/brrito/internal/recipe"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/pkg/errors"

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
	f, err := Parse("brrito.toml", []byte(testFile))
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
	f, err := Parse("brrito.toml", []byte("schema = 1\n"))
	require.NoError(t, err)
	assert.Empty(t, f.Instances)
}

func TestParse_Errors(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "no_schema", data: "", want: "brrito.toml has no schema, and this brrito reads schema = 1"},
		{name: "newer_schema", data: "schema = 2", want: "brrito.toml has schema 2, and this brrito reads 1"},
		{name: "syntax", data: "schema = 1\n[[instance]\n", want: "could not parse brrito.toml"},
		{name: "unknown_key", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nport = 7474\n", want: "could not parse brrito.toml: unknown key"},
		{name: "upper_case_key", data: "schema = 1\n[[instance]]\nRecipe = \"autobrr\"\nowner = \"ze0s\"\n", want: "could not parse brrito.toml: unknown key 'Recipe' in instance 1, and keys are lower case"},
		{
			// The decoder would read both as recipe, and keep the last.
			name: "key_in_two_cases",
			data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nRecipe = \"qui\"\nowner = \"ze0s\"\n",
			want: "unknown key 'Recipe' in instance 1",
		},
		{name: "upper_case_set", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\n[instance.SET]\nport = 1\n", want: "unknown key 'SET' in instance 1"},
		{name: "upper_case_top", data: "Schema = 1\n", want: "unknown key 'Schema', and keys are lower case"},
		{name: "single_table", data: "schema = 1\n[instance]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\n", want: "could not parse brrito.toml: each instance is an [[instance]] table"},
		{name: "set_float", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nset = { port = 74.74 }\n", want: "invalid instance 1 in brrito.toml: set port must be a string, a whole number or a boolean"},
		{name: "set_array", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nset = { port = [1] }\n", want: "set port must be a string"},
		{name: "set_no_name", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nset = { \"\" = 1 }\n", want: "invalid instance 1: a value is set with no name"},
		{name: "no_recipe", data: "schema = 1\n[[instance]]\nowner = \"ze0s\"\n", want: "invalid brrito.toml: invalid instance 1: no recipe"},
		{name: "bad_owner", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"../root\"\n", want: "invalid instance owner '../root'"},
		{name: "bad_name", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nname = \"Autobrr\"\n", want: "invalid instance name 'Autobrr'"},
		{name: "sha256_alone", data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nsha256 = \"abc\"\n", want: "a sha256 pins the build at a url, and no url was given"},
		{
			// The engine uses a name once on a machine, whoever owns it.
			name: "name_twice",
			data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"anna\"\n",
			want: "invalid brrito.toml: two instances are named autobrr",
		},
		{
			name: "name_twice_by_default",
			data: "schema = 1\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\n[[instance]]\nrecipe = \"radarr\"\nowner = \"ze0s\"\nname = \"autobrr\"\n",
			want: "two instances are named autobrr",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse("brrito.toml", []byte(tt.data))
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

	// What brrito writes, it reads back as it was.
	back, err := Parse("brrito.toml", data)
	require.NoError(t, err)
	assert.Equal(t, f, back)
}

func TestEncode_Empty(t *testing.T) {
	data, err := (&File{}).Encode()
	require.NoError(t, err)

	back, err := Parse("brrito.toml", data)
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
			// A url without a version names the build as brrito install does:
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

	// A name is used once on a machine, whoever owns the instance.
	_, err = f.Ask(Instance{Recipe: "autobrr", Owner: "anna"})
	require.EqualError(t, err, "instance name 'autobrr' is taken by ze0s/autobrr")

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
	recipes := map[string]*recipe.Recipe{
		"autobrr": {Name: "autobrr", Inputs: map[string]recipe.Input{
			"port": {Type: "port", Default: int64(7474)},
			"host": {Type: "string", Default: "127.0.0.1"},
		}},
		"qbittorrent": {
			Name: "qbittorrent",
			Inputs: map[string]recipe.Input{
				"port":  {Type: "port", Default: int64(8080)},
				"token": {Type: "string"},
			},
			Variants: map[string]recipe.Variant{"libtorrent": {Values: []string{"1.2", "2.1"}, Default: "2.1"}},
		},
	}

	f := FromState([]state.Instance{
		{
			// All at the defaults, and an input the recipe dropped since.
			Owner: "ze0s", Name: "autobrr",
			Recipe: "autobrr", Version: "1.50.0",
			Inputs: map[string]string{"port": "7474", "host": "127.0.0.1", "dropped": "x"},
		},
		{
			// A port taken past the default, an input without one, and
			// a variant other than the default.
			Owner: "ze0s", Name: "qbittorrent2",
			Recipe: "qbittorrent", Version: "own",
			Inputs:   map[string]string{"port": "8081", "token": "abc"},
			Variants: map[string]string{"libtorrent": "1.2"},
			URL:      "/root/qbittorrent-nox", SHA256: "abc",
		},
		{
			Owner: "ze0s", Name: "qbittorrent",
			Recipe: "qbittorrent", Version: "5.3.1",
			Inputs:   map[string]string{"port": "8080", "token": "def"},
			Variants: map[string]string{"libtorrent": "2.1"},
		},
		{
			// A recipe this brrito no longer ships keeps all.
			Owner: "ze0s", Name: "gone",
			Recipe: "gone", Version: "1.0.0",
			Inputs: map[string]string{"port": "9000"},
		},
	}, recipes)

	assert.Equal(t, []Instance{
		// A version the instance runs is no limit the user set.
		{Recipe: "autobrr", Owner: "ze0s"},
		{
			Recipe: "qbittorrent", Owner: "ze0s", Name: "qbittorrent2", Version: "own",
			URL: "/root/qbittorrent-nox", SHA256: "abc",
			Set: map[string]string{"port": "8081", "token": "abc", "libtorrent": "1.2"},
		},
		{Recipe: "qbittorrent", Owner: "ze0s", Set: map[string]string{"token": "def"}},
		{Recipe: "gone", Owner: "ze0s", Set: map[string]string{"port": "9000"}},
	}, f.Instances)

	require.NoError(t, f.Validate())
}

// An app that is installed once for the machine has an entry with no owner.
func TestNoOwner(t *testing.T) {
	f := &File{Instances: []Instance{{Recipe: "autobrr", Owner: "ze0s"}}}

	entry, err := f.Ask(Instance{Recipe: "nginx"})
	require.NoError(t, err)
	assert.Equal(t, Instance{Recipe: "nginx"}, entry)
	assert.Equal(t, state.Key{Name: "nginx"}, entry.Key())

	// Asked for again, it is the same entry.
	_, err = f.Ask(Instance{Recipe: "nginx", Name: "nginx"})
	require.NoError(t, err)
	require.Len(t, f.Instances, 2)

	// Its name is taken for every owner, and it takes none that an owner has.
	_, err = f.Ask(Instance{Recipe: "autobrr", Owner: "ze0s", Name: "nginx"})
	require.EqualError(t, err, "instance name 'nginx' is taken by nginx")

	_, err = f.Ask(Instance{Recipe: "autobrr"})
	require.EqualError(t, err, "instance name 'autobrr' is taken by ze0s/autobrr")

	data, err := f.Encode()
	require.NoError(t, err)
	assert.Equal(t, header+`schema = 1

[[instance]]
recipe = 'autobrr'
owner = 'ze0s'

[[instance]]
recipe = 'nginx'
`, string(data))

	back, err := Parse("brrito.toml", data)
	require.NoError(t, err)
	assert.Equal(t, f, back)

	_, found := back.Find(state.Key{Name: "nginx"})
	assert.True(t, found)

	_, found = back.Find(state.Key{Owner: "ze0s", Name: "nginx"})
	assert.False(t, found)

	assert.True(t, back.Delete(state.Key{Name: "nginx"}))
	assert.Equal(t, []Instance{{Recipe: "autobrr", Owner: "ze0s"}}, back.Instances)

	// An owner written as empty is none.
	back, err = Parse("brrito.toml", []byte("schema = 1\n[[instance]]\nrecipe = \"nginx\"\nowner = \"\"\n"))
	require.NoError(t, err)
	assert.Equal(t, []Instance{{Recipe: "nginx"}}, back.Instances)

	_, err = Parse("brrito.toml", []byte("schema = 1\n[[instance]]\nrecipe = \"nginx\"\n[[instance]]\nrecipe = \"autobrr\"\nowner = \"ze0s\"\nname = \"nginx\"\n"))
	require.ErrorContains(t, err, "two instances are named nginx")
}

func TestFromState_NoOwner(t *testing.T) {
	nginx := &recipe.Recipe{Name: "nginx", Source: recipe.Source{Default: recipe.SourcePackage, Package: &recipe.Package{Name: "nginx"}}}

	f := FromState([]state.Instance{{Name: "nginx", Recipe: "nginx", Source: "package"}}, map[string]*recipe.Recipe{"nginx": nginx})

	assert.Equal(t, []Instance{{Recipe: "nginx"}}, f.Instances)
	require.NoError(t, f.Validate())
}

// An entry names the source of an instance that runs from another kind than
// its recipe's default, so a file made of state installs it the same way.
func TestFromState_Source(t *testing.T) {
	both := recipe.Source{Default: recipe.SourcePrebuilt, Prebuilt: &recipe.Prebuilt{}, Image: &recipe.Image{}}
	recipes := map[string]*recipe.Recipe{
		"autobrr": {Name: "autobrr", Source: both, Inputs: map[string]recipe.Input{"port": {Type: "port", Default: int64(7474)}}},
	}

	f := FromState([]state.Instance{
		{Owner: "ze0s", Name: "autobrr", Recipe: "autobrr", Source: recipe.SourcePrebuilt, Inputs: map[string]string{"port": "7474"}},
		{
			Owner: "ze0s", Name: "boxed", Recipe: "autobrr", Source: recipe.SourceImage,
			Inputs: map[string]string{"port": "7475", recipe.SetDataRoot: "/srv/media"},
		},
		// State from before brrito recorded a source runs the download.
		{Owner: "ze0s", Name: "older", Recipe: "autobrr", Inputs: map[string]string{"port": "7476"}},
		// With its recipe gone, nothing says what the default was.
		{Owner: "ze0s", Name: "gone", Recipe: "gone", Source: recipe.SourceImage},
	}, recipes)

	assert.Equal(t, []Instance{
		{Recipe: "autobrr", Owner: "ze0s"},
		{Recipe: "autobrr", Owner: "ze0s", Name: "boxed", Source: recipe.SourceImage, Set: map[string]string{"port": "7475", recipe.SetDataRoot: "/srv/media"}},
		{Recipe: "autobrr", Owner: "ze0s", Name: "older", Set: map[string]string{"port": "7476"}},
		{Recipe: "gone", Owner: "ze0s", Source: recipe.SourceImage},
	}, f.Instances)

	require.NoError(t, f.Validate())

	// The file reads back as it was written.
	data, err := f.Encode()
	require.NoError(t, err)
	assert.Contains(t, string(data), "name = 'boxed'\nsource = 'image'\n")

	back, err := Parse("brrito.toml", data)
	require.NoError(t, err)
	assert.True(t, f.Equal(back))

	other := &File{Instances: slices.Clone(f.Instances)}
	other.Instances[1].Source = ""
	assert.False(t, f.Equal(other))

	// Once the image is the default, the older instance is the one off it.
	recipes["autobrr"].Source.Default = recipe.SourceImage

	f = FromState([]state.Instance{
		{Owner: "ze0s", Name: "boxed", Recipe: "autobrr", Source: recipe.SourceImage},
		{Owner: "ze0s", Name: "older", Recipe: "autobrr"},
	}, recipes)

	assert.Equal(t, []Instance{
		{Recipe: "autobrr", Owner: "ze0s", Name: "boxed"},
		{Recipe: "autobrr", Owner: "ze0s", Name: "older", Source: recipe.SourcePrebuilt},
	}, f.Instances)
}

// State keeps the builder of every instance from a build and its patches
// directory when that is not its own, and an entry names the builder only
// when a new machine would not pick it.
func TestFromState_Build(t *testing.T) {
	recipes := map[string]*recipe.Recipe{
		"torrent": {
			Name: "torrent",
			Source: recipe.Source{
				Default:  recipe.SourcePrebuilt,
				Prebuilt: &recipe.Prebuilt{},
				Build:    &recipe.Build{Builders: []string{recipe.BuilderContainer, recipe.BuilderHost}},
			},
		},
	}

	f := FromState([]state.Instance{
		{
			Owner: "ze0s", Name: "torrent", Recipe: "torrent", Source: recipe.SourceBuild,
			Inputs: map[string]string{recipe.SetBuilder: recipe.BuilderContainer},
		},
		{
			Owner: "ze0s", Name: "racing", Recipe: "torrent", Source: recipe.SourceBuild,
			Inputs: map[string]string{recipe.SetBuilder: recipe.BuilderHost, recipe.SetPatches: "/root/racing"},
		},
	}, recipes)

	assert.Equal(t, []Instance{
		{Recipe: "torrent", Owner: "ze0s", Source: recipe.SourceBuild},
		{
			Recipe: "torrent", Owner: "ze0s", Name: "racing", Source: recipe.SourceBuild,
			Set: map[string]string{recipe.SetBuilder: recipe.BuilderHost, recipe.SetPatches: "/root/racing"},
		},
	}, f.Instances)

	require.NoError(t, f.Validate())
}

func TestCheckEntry_Source(t *testing.T) {
	both := &recipe.Recipe{Name: "autobrr", Source: recipe.Source{Default: recipe.SourcePrebuilt, Prebuilt: &recipe.Prebuilt{}, Image: &recipe.Image{}}}
	boxed := &recipe.Recipe{Name: "boxed", Source: recipe.Source{Default: recipe.SourceImage, Image: &recipe.Image{}}}
	nginx := &recipe.Recipe{Name: "nginx", Source: recipe.Source{Default: recipe.SourcePackage, Package: &recipe.Package{Name: "nginx"}}}

	require.NoError(t, CheckEntry(both, Instance{Recipe: "autobrr", Owner: "ze0s", Source: recipe.SourceImage}))
	require.NoError(t, CheckEntry(both, Instance{Recipe: "autobrr", Owner: "ze0s", Source: recipe.SourcePrebuilt, URL: "/root/autobrr.tar.gz", SHA256: "abc"}))
	require.NoError(t, CheckEntry(nginx, Instance{Recipe: "nginx", Source: recipe.SourcePackage}))

	// A kind the recipe does not have is the engine's to refuse, of that
	// instance: the entry of one that runs from a kind its recipe dropped
	// has to leave the file readable for the remove.
	require.NoError(t, CheckEntry(both, Instance{Recipe: "autobrr", Owner: "ze0s", Source: recipe.SourcePackage}))

	tests := []struct {
		name    string
		recipe  *recipe.Recipe
		entry   Instance
		wantErr string
	}{
		{
			name:    "no_kind_at_all",
			recipe:  nginx,
			entry:   Instance{Recipe: "nginx", Source: "docker"},
			wantErr: "'docker' is no kind of source: brrito has prebuilt, image, build, package",
		},
		{
			name:    "a_build_of_the_users_as_an_image",
			recipe:  both,
			entry:   Instance{Recipe: "autobrr", Owner: "ze0s", Source: recipe.SourceImage, URL: "/root/autobrr.tar.gz", SHA256: "abc"},
			wantErr: "recipe autobrr runs from an image here, which its lock pins, and takes no url or sha256",
		},
		{
			name:    "a_build_of_the_users_where_the_image_is_the_default",
			recipe:  boxed,
			entry:   Instance{Recipe: "boxed", Owner: "ze0s", URL: "/root/boxed.tar.gz", SHA256: "abc"},
			wantErr: "recipe boxed runs from an image here, which its lock pins, and takes no url or sha256",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckEntry(tt.recipe, tt.entry)
			require.EqualError(t, err, tt.wantErr)
			assert.True(t, errors.IsInvalid(err))
		})
	}
}

// An install with --source names it in the entry, and one without leaves
// the entry's as it is.
func TestFile_Ask_Source(t *testing.T) {
	f := &File{}

	entry, err := f.Ask(Instance{Recipe: "autobrr", Owner: "ze0s", Source: recipe.SourceImage})
	require.NoError(t, err)
	assert.Equal(t, recipe.SourceImage, entry.Source)

	entry, err = f.Ask(Instance{Recipe: "autobrr", Owner: "ze0s", Set: map[string]string{"port": "7475"}})
	require.NoError(t, err)
	assert.Equal(t, recipe.SourceImage, entry.Source)

	entry, err = f.Ask(Instance{Recipe: "autobrr", Owner: "ze0s", Source: recipe.SourcePrebuilt})
	require.NoError(t, err)
	assert.Equal(t, recipe.SourcePrebuilt, entry.Source)
}

func TestFile_CheckRecipes(t *testing.T) {
	recipes := map[string]*recipe.Recipe{
		"autobrr": {Name: "autobrr", Source: recipe.Source{Prebuilt: &recipe.Prebuilt{}}},
		"nginx":   {Name: "nginx", Source: recipe.Source{Package: &recipe.Package{Name: "nginx"}}},
	}

	find := func(name string) (*recipe.Recipe, error) {
		if r, ok := recipes[name]; ok {
			return r, nil
		}

		return nil, errors.New("could not find recipe: %s", name)
	}

	tests := []struct {
		name    string
		entries []Instance
		wantErr string
		// prefix holds the error to start with wantErr.
		prefix bool
	}{
		{name: "none"},
		{name: "each_as_its_recipe_says", entries: []Instance{{Recipe: "autobrr", Owner: "ze0s"}, {Recipe: "nginx"}}},
		{
			// The engine refuses it alone, and applies the others.
			name:    "recipe_brrito_does_not_have",
			entries: []Instance{{Recipe: "gone"}, {Recipe: "gone", Owner: "ze0s", Name: "gone2"}},
		},
		{
			name:    "no_owner",
			entries: []Instance{{Recipe: "nginx"}, {Recipe: "autobrr"}},
			wantErr: "invalid instance 2: no owner",
		},
		{
			name:    "owner_on_an_app_of_the_machine",
			entries: []Instance{{Recipe: "nginx", Owner: "ze0s"}},
			wantErr: "invalid instance 1: recipe nginx is installed once for the machine, and takes no owner",
		},
		{
			name:    "name_on_an_app_of_the_machine",
			entries: []Instance{{Recipe: "nginx", Name: "web"}},
			wantErr: "invalid instance 1: recipe nginx is installed once for the machine, as nginx, and takes no other name",
		},
		{name: "its_own_name_on_an_app_of_the_machine", entries: []Instance{{Recipe: "nginx", Name: "nginx"}}},
		{
			name:    "version_on_an_app_of_the_machine",
			entries: []Instance{{Recipe: "nginx", Version: "1.26.3"}},
			wantErr: "invalid instance 1: recipe nginx installs the package nginx in the version this machine's release ships, and takes no version, url or sha256",
		},
		{
			name:    "url_on_an_app_of_the_machine",
			entries: []Instance{{Recipe: "nginx", URL: "https://example.com/nginx"}},
			wantErr: "invalid instance 1: recipe nginx installs the package nginx",
			prefix:  true,
		},
		{
			name:    "sha256_on_an_app_of_the_machine",
			entries: []Instance{{Recipe: "nginx", SHA256: "0000"}},
			wantErr: "invalid instance 1: recipe nginx installs the package nginx",
			prefix:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := (&File{Instances: tt.entries}).CheckRecipes(find)
			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			assert.True(t, errors.IsInvalid(err))

			if tt.prefix {
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.EqualError(t, err, tt.wantErr)
		})
	}
}

func TestOrdered(t *testing.T) {
	recipes := map[string]*recipe.Recipe{
		"app":    {Name: "app"},
		"nginx":  {Name: "nginx", Provides: []string{"proxy"}},
		"site":   {Name: "site", Requires: []string{"proxy"}},
		"client": {Name: "client", Provides: []string{"torrent-client"}},
		"needy":  {Name: "needy", Requires: []string{"torrent-client", "proxy"}},
		"chain":  {Name: "chain", Requires: []string{"torrent-client"}, Provides: []string{"indexer"}},
		"last":   {Name: "last", Requires: []string{"indexer"}},
		"one":    {Name: "one", Provides: []string{"a"}},
		"two":    {Name: "two", Requires: []string{"a"}, Provides: []string{"b"}},
		"three":  {Name: "three", Requires: []string{"b"}, Provides: []string{"a"}},
		"egg":    {Name: "egg", Requires: []string{"hen"}, Provides: []string{"egg"}},
		"hen":    {Name: "hen", Requires: []string{"egg"}, Provides: []string{"hen"}},
	}

	find := func(name string) (*recipe.Recipe, error) {
		if r, ok := recipes[name]; ok {
			return r, nil
		}

		return nil, errors.New("could not find recipe: %s", name)
	}

	names := func(entries []Instance) []string {
		out := make([]string, 0, len(entries))
		for _, entry := range entries {
			out = append(out, entry.Key().String())
		}

		return out
	}

	tests := []struct {
		name    string
		entries []Instance
		want    []string
		wantErr string
	}{
		{name: "none", want: []string{}},
		{
			name:    "as_they_come",
			entries: []Instance{{Recipe: "site", Owner: "ze0s"}, {Recipe: "app", Owner: "ze0s"}, {Recipe: "client", Owner: "ze0s"}},
			want:    []string{"ze0s/site", "ze0s/app", "ze0s/client"},
		},
		{
			name:    "the_machines_provider_first",
			entries: []Instance{{Recipe: "app", Owner: "ze0s"}, {Recipe: "site", Owner: "ze0s"}, {Recipe: "site", Owner: "bob", Name: "site2"}, {Recipe: "nginx"}, {Recipe: "app", Owner: "bob", Name: "app2"}},
			want:    []string{"ze0s/app", "nginx", "ze0s/site", "bob/site2", "bob/app2"},
		},
		{
			name:    "its_owners_provider_first",
			entries: []Instance{{Recipe: "needy", Owner: "ze0s"}, {Recipe: "client", Owner: "ze0s"}, {Recipe: "nginx"}},
			want:    []string{"ze0s/client", "nginx", "ze0s/needy"},
		},
		{
			// bob's client is nothing to ze0s.
			name:    "another_owners_provider_stays",
			entries: []Instance{{Recipe: "chain", Owner: "ze0s"}, {Recipe: "client", Owner: "bob"}},
			want:    []string{"ze0s/chain", "bob/client"},
		},
		{
			name:    "a_chain",
			entries: []Instance{{Recipe: "last", Owner: "ze0s"}, {Recipe: "chain", Owner: "ze0s"}, {Recipe: "client", Owner: "ze0s"}},
			want:    []string{"ze0s/client", "ze0s/chain", "ze0s/last"},
		},
		{
			name:    "two_providers",
			entries: []Instance{{Recipe: "chain", Owner: "ze0s"}, {Recipe: "client", Owner: "ze0s"}, {Recipe: "client", Owner: "ze0s", Name: "client2"}},
			want:    []string{"ze0s/client", "ze0s/chain", "ze0s/client2"},
		},
		{
			// The file three installs made, one after the other. The last
			// provides what the second needs, and needs the second. One
			// provider ahead is enough, so the file applies as it stands.
			name:    "a_provider_that_needs_the_one_it_provides_to",
			entries: []Instance{{Recipe: "one", Owner: "ze0s"}, {Recipe: "two", Owner: "ze0s"}, {Recipe: "three", Owner: "ze0s"}},
			want:    []string{"ze0s/one", "ze0s/two", "ze0s/three"},
		},
		{
			name:    "the_same_from_its_end",
			entries: []Instance{{Recipe: "three", Owner: "ze0s"}, {Recipe: "two", Owner: "ze0s"}, {Recipe: "one", Owner: "ze0s"}},
			want:    []string{"ze0s/one", "ze0s/two", "ze0s/three"},
		},
		{
			name:    "the_two_alone_have_no_order",
			entries: []Instance{{Recipe: "two", Owner: "ze0s"}, {Recipe: "three", Owner: "ze0s"}},
			wantErr: "ze0s/two, ze0s/three each need what another of them provides, so none can go first",
		},
		{
			name:    "a_recipe_brrito_does_not_have",
			entries: []Instance{{Recipe: "gone", Owner: "ze0s"}, {Recipe: "site", Owner: "ze0s"}, {Recipe: "nginx"}},
			want:    []string{"ze0s/gone", "nginx", "ze0s/site"},
		},
		{
			name:    "each_needs_the_other",
			entries: []Instance{{Recipe: "app", Owner: "ze0s"}, {Recipe: "egg", Owner: "ze0s"}, {Recipe: "hen", Owner: "ze0s"}},
			wantErr: "ze0s/egg, ze0s/hen each need what another of them provides, so none can go first",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := slices.Clone(tt.entries)

			got, err := Ordered(tt.entries, find, nil)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				assert.True(t, errors.IsInvalid(err))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, names(got))

			// The entries it was given are as they were.
			assert.Equal(t, before, tt.entries)
		})
	}
}

// The login in front of a route is a setting of the instance and no input
// of its recipe. An instance that turned it off keeps it off in the file.
func TestFromState_BasicAuth(t *testing.T) {
	recipes := map[string]*recipe.Recipe{
		"autobrr": {
			Name:   "autobrr",
			Inputs: map[string]recipe.Input{"port": {Type: "port", Default: int64(7474)}},
			Route:  &recipe.Route{Port: "{{inputs.port}}"},
		},
		"plain": {Name: "plain"},
	}

	f := FromState([]state.Instance{
		{Owner: "ze0s", Name: "autobrr", Recipe: "autobrr", Inputs: map[string]string{"port": "7474", "basic_auth": "true"}},
		{Owner: "ze0s", Name: "open", Recipe: "autobrr", Inputs: map[string]string{"port": "7475", "basic_auth": "false"}},
		// A recipe that lost its route has no such setting to keep.
		{Owner: "ze0s", Name: "plain", Recipe: "plain", Inputs: map[string]string{"basic_auth": "false"}},
	}, recipes)

	assert.Equal(t, []Instance{
		{Recipe: "autobrr", Owner: "ze0s"},
		{Recipe: "autobrr", Owner: "ze0s", Name: "open", Set: map[string]string{"port": "7475", "basic_auth": "false"}},
		{Recipe: "plain", Owner: "ze0s"},
	}, f.Instances)
}

// An entry that runs from an image waits for what runs a container, which
// its recipe does not name. The same recipe from a download waits for none.
// An entry that names the instance it drives waits for that entry, where
// another one ahead of it provides the same.
func TestOrdered_Named(t *testing.T) {
	recipes := map[string]*recipe.Recipe{
		"client": {Name: "client", Provides: []string{"torrent-client"}},
		"ui": {Name: "ui", Requires: []string{"torrent-client"}, Inputs: map[string]recipe.Input{
			"client": {Type: recipe.InputTypeInstance, Provides: "torrent-client", Default: "client"},
			"host":   {Type: recipe.InputTypeString, Default: "client2"},
		}},
	}

	find := func(name string) (*recipe.Recipe, error) {
		return recipes[name], nil
	}

	tests := []struct {
		name    string
		entries []Instance
		want    []string
	}{
		{
			name: "the_default",
			entries: []Instance{
				{Recipe: "client", Owner: "ze0s", Name: "other"},
				{Recipe: "ui", Owner: "ze0s"},
				{Recipe: "client", Owner: "ze0s"},
			},
			want: []string{"ze0s/other", "ze0s/client", "ze0s/ui"},
		},
		{
			name: "the_one_it_sets",
			entries: []Instance{
				{Recipe: "client", Owner: "ze0s"},
				{Recipe: "ui", Owner: "ze0s", Set: map[string]string{"client": "client2"}},
				{Recipe: "client", Owner: "ze0s", Name: "client2"},
			},
			want: []string{"ze0s/client", "ze0s/client2", "ze0s/ui"},
		},
		{
			// The name is of an instance on the machine, or of none, which
			// the engine says.
			name: "a_name_that_is_no_entry",
			entries: []Instance{
				{Recipe: "ui", Owner: "ze0s", Set: map[string]string{"client": "elsewhere"}},
				{Recipe: "client", Owner: "ze0s"},
			},
			want: []string{"ze0s/client", "ze0s/ui"},
		},
		{
			name: "another_owners_entry_of_that_name",
			entries: []Instance{
				{Recipe: "client", Owner: "ze0s", Name: "mine"},
				{Recipe: "ui", Owner: "ze0s", Set: map[string]string{"client": "mine"}},
				{Recipe: "client", Owner: "bob"},
			},
			want: []string{"ze0s/mine", "ze0s/ui", "bob/client"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ordered, err := Ordered(tt.entries, find, nil)
			require.NoError(t, err)

			keys := make([]string, 0, len(ordered))
			for _, entry := range ordered {
				keys = append(keys, entry.Key().String())
			}

			assert.Equal(t, tt.want, keys)
		})
	}
}

func TestOrdered_Image(t *testing.T) {
	recipes := map[string]*recipe.Recipe{
		"podman": {Name: "podman", Provides: []string{recipe.CapabilityContainerRuntime}},
		"autobrr": {Name: "autobrr", Source: recipe.Source{
			Default: recipe.SourcePrebuilt, Prebuilt: &recipe.Prebuilt{}, Image: &recipe.Image{},
		}},
		"boxed": {Name: "boxed", Source: recipe.Source{Default: recipe.SourceImage, Image: &recipe.Image{}}},
	}

	find := func(name string) (*recipe.Recipe, error) {
		return recipes[name], nil
	}

	ordered, err := Ordered([]Instance{
		{Recipe: "autobrr", Owner: "ze0s", Name: "contained", Source: recipe.SourceImage},
		{Recipe: "boxed", Owner: "ze0s"},
		{Recipe: "autobrr", Owner: "ze0s"},
		{Recipe: "podman"},
	}, find, nil)
	require.NoError(t, err)

	keys := make([]string, 0, len(ordered))
	for _, entry := range ordered {
		keys = append(keys, entry.Key().String())
	}

	assert.Equal(t, []string{"ze0s/autobrr", "podman", "ze0s/contained", "ze0s/boxed"}, keys)

	// An entry that names no kind is of the one its instance runs from,
	// and waits for Podman as that one does.
	ordered, err = Ordered([]Instance{
		{Recipe: "autobrr", Owner: "ze0s"},
		{Recipe: "autobrr", Owner: "ze0s", Name: "other"},
		{Recipe: "podman"},
	}, find, map[state.Key]string{{Owner: "ze0s", Name: "autobrr"}: recipe.SourceImage})
	require.NoError(t, err)

	keys = keys[:0]
	for _, entry := range ordered {
		keys = append(keys, entry.Key().String())
	}

	assert.Equal(t, []string{"ze0s/other", "podman", "ze0s/autobrr"}, keys)
}
