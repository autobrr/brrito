package cli

import (
	"path/filepath"
	"strings"

	"github.com/autobrr/brrito/internal/buildinfo"
	"github.com/autobrr/brrito/internal/engine"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/spf13/cobra"
)

const buildLong = `Compile an app with no instance, and write the build as files.

Build compiles a version of a recipe from the sources the recipe pins by
their sha256, as install --source build does, and installs nothing: no
instance, no unit, no entry in brrito.toml. It is how the builds brrito
publishes are made, and how to try a change to a recipe's build.

It writes three files to the --out-dir directory, each named after the
recipe, the version, the variant values and the architecture:

  <name>.tar.gz           what the build installed, as a prebuilt source of
                          the tar.gz format unpacks it, with the recipe's
                          bins at their paths
  <name>.tar.gz.sha256    the sha256 of that file, as sha256sum --check
                          reads it
  <name>.manifest.json    what went into the build: its sources, the hash of
                          the recipe's script and patches, the builder image,
                          the build's identity, the sha256 of each program,
                          and the brrito that ran it

The identity is a hash over the version, the script, the recipe's patches,
the sources, bins and variants, the builder image's digest or the host
release, and the build's packages. It leaves out the architecture, so the
amd64 and arm64 builds of one version have the same identity. A published
build is current while the lock on brrito's main gives its manifest's
identity. A build with --set patches has no identity, since it is not the
recipe's build, and neither has one taken from the store, which may have
been compiled with other packages.

The build runs in a container with no network, which needs Podman, and its
program runs on every release. With --set builder=host it runs on the machine
against the release's own libraries: brrito installs the build's packages with
apt, the program runs on that release alone, and the files carry the
release's name. --set patches=<directory> applies the .patch files of a
directory to the sources, as an instance's patches are, and the manifest
lists them.

--set also takes the recipe's variants, such as libtorrent=1.2. An input, a
port for one, belongs to an instance and is refused.

Build compiles for the machine it runs on. --arch is there for a script to
say what it expects: one that is not the machine's is refused.

--output=json prints the result as the last line when the build is done:
the paths of the three files, the archive's sha256 and size, the build's id
and identity, and whether this run compiled it or took it from the store. A
run that compiles prints a build and a built event before it, a line each,
as an install does.

The build is kept in brrito's store. An instance of the same version,
variants, builder and patches then installs without compiling, and a second
build of the same writes the files again from the store.`

func CommandBuild(a *app) *cobra.Command {
	var command = &cobra.Command{
		Use:   "build <recipe> --out-dir <directory>",
		Short: "Compile an app with no instance, and write the build as files",
		Long:  buildLong,
		Example: `  brrito build qbittorrent --out-dir ./out
  brrito build qbittorrent --version 5.3.1 --set libtorrent=1.2 --arch amd64 --out-dir /srv/builds
  brrito build qbittorrent --set builder=host --set patches=/root/racing-patches --out-dir ./out
  brrito build qbittorrent --out-dir ./out --output=json`,
		Args: cobra.ExactArgs(1),
	}

	var (
		version string
		sets    []string
		arch    string
		outDir  string
		output  string
	)

	command.Flags().StringVar(&version, "version", "", "version to build (default: the newest the recipe builds for the variants)")
	command.Flags().StringArrayVar(&sets, "set", nil, "set a variant, builder or patches as name=value, once per name")
	command.Flags().StringVar(&arch, "arch", "", "architecture the build is expected to be of, amd64 or arm64, which has to be the machine's (default: the machine's)")
	command.Flags().StringVar(&outDir, "out-dir", "", "directory to write the files to, which is made when missing")
	addOutputFlag(command, &output)

	command.RunE = func(cmd *cobra.Command, args []string) error {
		set, err := parseSet(sets)
		if err != nil {
			return err
		}

		out, err := newPrinter(cmd.OutOrStdout(), output)
		if err != nil {
			return err
		}

		dir, err := buildOutDir(outDir)
		if err != nil {
			return err
		}

		e, err := a.engine()
		if err != nil {
			return err
		}

		e.OnEvent(out.event)

		commit, modified := buildinfo.Revision()

		export, err := e.Export(cmd.Context(), engine.ExportRequest{
			Recipe:  args[0],
			Version: version,
			Set:     set,
			Arch:    arch,
			Output:  dir,
			Brrito:  engine.ManifestBrrito{Version: buildinfo.Version, Commit: commit, Modified: modified},
		})
		if err != nil {
			return err
		}

		if out.json {
			return out.value(newBuiltJSON(export))
		}

		if !export.Built {
			out.line("build %s is in the store already, and was not compiled again", export.Manifest.Build.ID)
		}

		out.line("wrote %s", export.Archive)
		out.line("wrote %s", export.Checksum)
		out.line("wrote %s", export.ManifestFile)

		return nil
	}

	return command
}

// builtJSON is what a build wrote, the last line of its output. The manifest file holds the rest, and
// is the same whether the build was compiled now or not.
type builtJSON struct {
	// ID is the build's name in the store.
	ID string `json:"id"`
	// Identity is what the build is published by, the same on every
	// architecture. It is empty for a build with patches of the user's,
	// and for one taken from the store.
	Identity string `json:"identity,omitzero"`
	// Compiled is false for a build the store held already, which was
	// written out as it was.
	Compiled bool `json:"compiled"`
	// Log is the file the compile's output is in, when this run compiled.
	Log      string `json:"log,omitzero"`
	Archive  string `json:"archive"`
	Checksum string `json:"checksum"`
	Manifest string `json:"manifest"`
	// SHA256 and Size are the archive's.
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func newBuiltJSON(export *engine.Export) builtJSON {
	return builtJSON{
		ID:       export.Manifest.Build.ID,
		Identity: export.Manifest.Build.Identity,
		Compiled: export.Built,
		Log:      export.Log,
		Archive:  export.Archive,
		Checksum: export.Checksum,
		Manifest: export.ManifestFile,
		SHA256:   export.Manifest.SHA256,
		Size:     export.Manifest.Size,
	}
}

// buildOutDir returns the directory a build's files go to, as an absolute
// path.
func buildOutDir(outDir string) (string, error) {
	if outDir == "" {
		return "", errors.Invalid("build writes files and needs --out-dir, a directory for them")
	}

	dir, err := filepath.Abs(outDir)
	if err != nil {
		return "", errors.MarkInvalid(errors.Wrap(err, "could not use --out-dir '%s'", outDir))
	}

	// A build clears its work directory, and the store and the cache hold
	// only what brrito made, which is what it may remove again.
	for _, own := range []string{stateDir, storeDir} {
		if dir == own || strings.HasPrefix(dir, own+string(filepath.Separator)) {
			return "", errors.Invalid("--out-dir '%s' is inside %s, which is brrito's own: name a directory outside it", outDir, own)
		}
	}

	return dir, nil
}
