package main

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

// fixture is the repository at both ends of a diff: the real recipes and the
// real e2e suite at the merge base, and a copy at the head that a test
// changes.
type fixture struct {
	t       *testing.T
	base    tree
	head    tree
	changed []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	return &fixture{
		t:    t,
		base: tree{recipes: copyDir(t, "../../../recipes"), suite: copyDir(t, "../../../test/e2e")},
		head: tree{recipes: copyDir(t, "../../../recipes"), suite: copyDir(t, "../../../test/e2e")},
	}
}

func copyDir(t *testing.T, dir string) fstest.MapFS {
	t.Helper()

	files := fstest.MapFS{}

	err := fs.WalkDir(os.DirFS(dir), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		data, err := fs.ReadFile(os.DirFS(dir), name)
		files[name] = &fstest.MapFile{Data: data, Mode: 0o644}

		return err
	})
	require.NoError(t, err)

	return files
}

// file returns the head's file system a repository path is in, and the path
// in it.
func (f *fixture) file(at tree, path string) (fstest.MapFS, string) {
	f.t.Helper()

	if name, ok := strings.CutPrefix(path, "recipes/"); ok {
		files, isMap := at.recipes.(fstest.MapFS)
		require.True(f.t, isMap)

		return files, name
	}

	name, ok := strings.CutPrefix(path, "test/e2e/")
	require.True(f.t, ok, "%s is neither a recipe nor a file of the suite", path)

	files, isMap := at.suite.(fstest.MapFS)
	require.True(f.t, isMap)

	return files, name
}

// edit replaces old with new in a file at the head, once.
func (f *fixture) edit(path, old, replacement string) *fixture {
	f.t.Helper()

	files, name := f.file(f.head, path)
	require.Contains(f.t, files, name)

	content := string(files[name].Data)
	require.Equal(f.t, 1, strings.Count(content, old), "%s holds '%s' once", path, old)

	files[name] = &fstest.MapFile{Data: []byte(strings.Replace(content, old, replacement, 1)), Mode: 0o644}

	return f.touch(path)
}

// editAll replaces every old with new in a file at the head.
func (f *fixture) editAll(path, old, replacement string) *fixture {
	f.t.Helper()

	files, name := f.file(f.head, path)
	require.Contains(f.t, files, name)

	content := string(files[name].Data)
	require.Contains(f.t, content, old)

	files[name] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(content, old, replacement)), Mode: 0o644}

	return f.touch(path)
}

// write sets a file at the head.
func (f *fixture) write(path, content string) *fixture {
	f.t.Helper()

	files, name := f.file(f.head, path)
	files[name] = &fstest.MapFile{Data: []byte(content), Mode: 0o644}

	return f.touch(path)
}

// remove deletes the files under a path at the head.
func (f *fixture) remove(path string) *fixture {
	f.t.Helper()

	files, name := f.file(f.head, path)
	for file := range files {
		if file == name || strings.HasPrefix(file, name+"/") {
			delete(files, file)
			f.touch(strings.TrimSuffix(path, name) + file)
		}
	}

	return f
}

// copyRecipe adds a recipe at the head as a copy of another under a new
// name.
func (f *fixture) copyRecipe(from, to string) *fixture {
	f.t.Helper()

	files, _ := f.file(f.head, "recipes/"+from)
	for file, data := range files {
		rest, ok := strings.CutPrefix(file, from+"/")
		if !ok {
			continue
		}

		content := string(data.Data)
		if rest == "recipe.toml" {
			content = strings.Replace(content, `name        = "`+from+`"`, `name        = "`+to+`"`, 1)
		}

		f.write("recipes/"+to+"/"+rest, content)
	}

	return f
}

// touch records changed paths, such as an engine file the fixture does not
// hold.
func (f *fixture) touch(paths ...string) *fixture {
	f.changed = append(f.changed, paths...)

	return f
}

func (f *fixture) plan() *plan {
	f.t.Helper()

	p, err := makePlan(input{diff: true, changed: f.changed, base: f.base, head: f.head})
	require.NoError(f.t, err)

	checkJobs(f.t, p.jobs)

	return p
}

// checkJobs holds every plan to what the e2e job needs of a job.
func checkJobs(t *testing.T, jobs []job) {
	t.Helper()

	for _, j := range jobs {
		require.NotEmpty(t, j.Name)
		require.NotEmpty(t, j.Label)
		require.NotEmpty(t, j.Images)
		require.NotEmpty(t, j.Runtimes)
		require.Positive(t, j.Timeout)

		// E2E_EXPECT applies to every runtime of the job, and a test of one
		// runtime skips in the other, so in a job of two each name carries
		// its runtime.
		if runtimes := strings.Fields(j.Runtimes); len(runtimes) > 1 {
			for name := range strings.FieldsSeq(j.Expect) {
				runtime, _, ok := strings.Cut(name, ":")
				require.True(t, ok && slices.Contains(runtimes, runtime), "%s of %s names no runtime of the job", name, j.Name)
			}
		}

		images := strings.Fields(j.Images)
		require.Len(t, images, strings.Count(j.Name, ",")+1, "%s names a release per image", j.Name)
	}
}

// labelled returns the jobs whose label starts with prefix.
func labelled(jobs []job, prefix string) []job {
	var out []job

	for _, j := range jobs {
		if strings.HasPrefix(j.Label, prefix) {
			out = append(out, j)
		}
	}

	return out
}

// imagesOfJobs returns every image of the jobs, in order.
func imagesOfJobs(jobs []job) []string {
	images := make([]string, 0, len(jobs))
	for _, j := range jobs {
		images = append(images, strings.Fields(j.Images)...)
	}

	return images
}
