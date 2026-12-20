package recipe

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Format writes the lock in its one canonical form, which brrito recipe
// lint holds every lock to and the bump bot writes. A diff of two locks in
// this form holds only what changed.
//
// The form: schema first, then the versions in the lock's own order, each
// with its downloads, each download followed by its extras in name order,
// then its images, then its builds. Downloads go by
// variant values and then architecture, images and builds by variant
// values, and the values of a variant in the order the recipe lists them.
// Every table has its keys in a fixed order, with the = signs lined up, and
// a key with no value is left out. Nothing else is kept, comments included.
//
// The versions keep their order because it is data: Newer goes by it for
// two versions whose numbers do not settle which is newer, and validate
// already holds the versions that are numbers to newest first. A build's
// sources keep theirs too, since that is the order the build gets them in.
// What is sorted is what the engine finds by its keys alone.
func (l *Lock) Format(variants map[string]Variant) []byte {
	var w lockWriter

	w.table("", []keyValue{{"schema", strconv.Itoa(l.Schema)}})

	for _, v := range l.Versions {
		w.table("[[version]]", []keyValue{{"version", tomlString(v.Version)}})

		for _, a := range sortedArtifacts(v.Prebuilt, variants) {
			w.table("[[version.prebuilt]]", []keyValue{
				{"arch", tomlString(a.Arch)},
				{"variants", tomlInline(a.Variants)},
				{"url", tomlString(a.URL)},
				{"sha256", tomlString(a.SHA256)},
			})

			for _, extra := range slices.SortedFunc(slices.Values(a.Extra), func(x, y ArtifactExtra) int { return cmp.Compare(x.Name, y.Name) }) {
				w.table("[[version.prebuilt.extra]]", []keyValue{
					{"name", tomlString(extra.Name)},
					{"url", tomlString(extra.URL)},
					{"sha256", tomlString(extra.SHA256)},
				})
			}
		}

		for _, i := range sortedImages(v.Images, variants) {
			w.table("[[version.image]]", []keyValue{
				{"arch", tomlArray(sortedArchs(i.Arch))},
				{"variants", tomlInline(i.Variants)},
				{"image", tomlString(i.Image)},
				{"digest", tomlString(i.Digest)},
			})
		}

		for _, b := range sortedBuilds(v.Builds, variants) {
			w.table("[[version.build]]", []keyValue{{"variants", tomlInline(b.Variants)}})

			for _, s := range b.Sources {
				w.table("[[version.build.source]]", []keyValue{
					{"name", tomlString(s.Name)},
					{"url", tomlString(s.URL)},
					{"sha256", tomlString(s.SHA256)},
					{"builder", tomlOptional(s.Builder)},
					{"arch", tomlOptional(s.Arch)},
				})
			}
		}
	}

	return w.Bytes()
}

type keyValue struct {
	key   string
	value string
}

// lockWriter writes tables with a blank line between them.
type lockWriter struct {
	bytes.Buffer
}

// table writes a header and its keys, with each = at the column of the
// longest key. A value that is empty is not written. A header that is empty
// writes the keys of the root table.
func (w *lockWriter) table(header string, values []keyValue) {
	values = slices.DeleteFunc(values, func(kv keyValue) bool { return kv.value == "" })

	if w.Len() > 0 {
		w.WriteString("\n")
	}

	if header != "" {
		w.WriteString(header)
		w.WriteString("\n")
	}

	width := 0
	for _, kv := range values {
		width = max(width, len(kv.key))
	}

	for _, kv := range values {
		fmt.Fprintf(w, "%-*s = %s\n", width, kv.key, kv.value)
	}
}

// variantRank orders sets of variant values by the recipe's lists: by the
// first variant in name order, then the next. A value the recipe does not
// list goes last, which validation refused anyway.
func variantRank(variants map[string]Variant) func(a, b map[string]string) int {
	return func(a, b map[string]string) int {
		for _, name := range slices.Sorted(maps.Keys(variants)) {
			values := variants[name].Values

			rank := func(value string) int {
				if n := slices.Index(values, value); n >= 0 {
					return n
				}

				return len(values)
			}

			if order := cmp.Compare(rank(a[name]), rank(b[name])); order != 0 {
				return order
			}
		}

		return 0
	}
}

func archRank(arch string) int {
	if n := slices.Index(architectures, arch); n >= 0 {
		return n
	}

	return len(architectures)
}

func sortedArtifacts(artifacts []Artifact, variants map[string]Variant) []Artifact {
	rank := variantRank(variants)

	return slices.SortedStableFunc(slices.Values(artifacts), func(a, b Artifact) int {
		return cmp.Or(rank(a.Variants, b.Variants), cmp.Compare(archRank(a.Arch), archRank(b.Arch)))
	})
}

func sortedImages(images []LockImage, variants map[string]Variant) []LockImage {
	rank := variantRank(variants)

	return slices.SortedStableFunc(slices.Values(images), func(a, b LockImage) int {
		return cmp.Or(rank(a.Variants, b.Variants), slices.CompareFunc(sortedArchs(a.Arch), sortedArchs(b.Arch), func(x, y string) int {
			return cmp.Compare(archRank(x), archRank(y))
		}))
	})
}

func sortedBuilds(builds []LockBuild, variants map[string]Variant) []LockBuild {
	rank := variantRank(variants)

	return slices.SortedStableFunc(slices.Values(builds), func(a, b LockBuild) int {
		return rank(a.Variants, b.Variants)
	})
}

func sortedArchs(archs []string) []string {
	return slices.SortedStableFunc(slices.Values(archs), func(a, b string) int {
		return cmp.Compare(archRank(a), archRank(b))
	})
}

// rxpBareKey is a key TOML takes without quotes.
var rxpBareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// tomlString writes a TOML basic string. Validation keeps control
// characters out of every value a lock holds, and they are escaped all the
// same, so the writer never writes a lock that does not read back.
func tomlString(s string) string {
	var b strings.Builder

	b.WriteByte('"')

	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}

	b.WriteByte('"')

	return b.String()
}

// tomlOptional writes a string, or nothing for an empty one, which leaves
// its key out.
func tomlOptional(s string) string {
	if s == "" {
		return ""
	}

	return tomlString(s)
}

func tomlArray(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, v := range values {
		quoted = append(quoted, tomlString(v))
	}

	return "[" + strings.Join(quoted, ", ") + "]"
}

// tomlInline writes variant values as an inline table in name order, or
// nothing when there are none.
func tomlInline(values map[string]string) string {
	if len(values) == 0 {
		return ""
	}

	pairs := make([]string, 0, len(values))

	for _, name := range slices.Sorted(maps.Keys(values)) {
		key := name
		if !rxpBareKey.MatchString(key) {
			key = tomlString(key)
		}

		pairs = append(pairs, key+" = "+tomlString(values[name]))
	}

	return "{ " + strings.Join(pairs, ", ") + " }"
}
