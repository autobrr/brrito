package main

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// splitReleases cuts releases, in order, into the fewest groups of even
// size whose each fits in capacity minutes, perRelease minutes a release. A
// release that does not fit alone gets a group of its own.
func splitReleases(rels []release, perRelease, capacity float64) [][]release {
	n := len(rels)

	groups := n
	for k := 1; k <= n; k++ {
		if float64((n+k-1)/k)*perRelease <= capacity {
			groups = k

			break
		}
	}

	out := make([][]release, 0, groups)

	start := 0
	for g := range groups {
		size := n / groups
		if g < n%groups {
			size++
		}

		out = append(out, rels[start:start+size])
		start += size
	}

	return out
}

// bin is one job of build tests: the tests it runs on each of its releases,
// and the minutes of each release.
type bin struct {
	tests    []string
	runs     map[string]buildRun
	releases []string
	minutes  []float64
}

func (b *bin) total() float64 {
	var sum float64
	for _, m := range b.minutes {
		sum += m
	}

	return sum
}

// key tells bins apart that run something else on a release: their tests
// and the subtests they expect.
func (b *bin) key() string {
	parts := make([]string, 0, len(b.tests))
	for _, test := range b.tests {
		parts = append(parts, expectOf(test, b.runs[test]))
	}

	return strings.Join(parts, " ")
}

// packBuilds packs build tests into VM jobs of buildJobCap minutes at most.
// Each release's tests are packed first, the longest first, each into the
// first job it fits in. Jobs that run the same tests on different releases
// are then packed together the same way, since a job runs its releases one
// after the other. only holds the jobs to some releases, and nil is every
// release.
func (p *planner) packBuilds(tests []string, only []string) []job {
	capacity := buildJobCap - jobMinutes

	var bins []*bin

	for _, rel := range releases {
		if only != nil && !slices.Contains(only, rel.name) {
			continue
		}

		bins = append(bins, p.packRelease(tests, rel.name, capacity)...)
	}

	byKey := map[string][]*bin{}
	for _, b := range bins {
		byKey[b.key()] = append(byKey[b.key()], b)
	}

	var jobs []job

	for _, key := range slices.Sorted(maps.Keys(byKey)) {
		for _, b := range firstFit(byKey[key], capacity, func(into, b *bin) {
			into.releases = append(into.releases, b.releases...)
			into.minutes = append(into.minutes, b.minutes...)
		}) {
			jobs = append(jobs, b.job())
		}
	}

	slices.SortStableFunc(jobs, func(a, b job) int {
		return cmp.Compare(releaseIndex(a.Name), releaseIndex(b.Name))
	})

	return jobs
}

// packRelease packs the tests that build on one release.
func (p *planner) packRelease(tests []string, rel string, capacity float64) []*bin {
	var single []*bin

	for _, test := range tests {
		run, ok := p.hostRuns(test)[rel]
		if !ok {
			continue
		}

		single = append(single, &bin{
			tests:    []string{test},
			runs:     map[string]buildRun{test: run},
			releases: []string{rel},
			minutes:  []float64{run.minutes},
		})
	}

	bins := firstFit(single, capacity, func(into, b *bin) {
		into.tests = append(into.tests, b.tests...)
		maps.Copy(into.runs, b.runs)
		into.minutes[0] += b.minutes[0]
	})

	for _, b := range bins {
		slices.Sort(b.tests)
	}

	return bins
}

// firstFit packs bins, the largest first, each into the first packed bin it
// fits in with merge, or else into one of its own.
func firstFit(items []*bin, capacity float64, merge func(into, b *bin)) []*bin {
	items = slices.Clone(items)
	slices.SortStableFunc(items, func(a, b *bin) int {
		return cmp.Compare(b.total(), a.total())
	})

	var packed []*bin

	for _, item := range items {
		placed := false

		for _, into := range packed {
			if into.total()+item.total() <= capacity {
				merge(into, item)

				placed = true

				break
			}
		}

		if !placed {
			packed = append(packed, item)
		}
	}

	return packed
}

func (b *bin) job() job {
	rels := make([]release, 0, len(b.releases))
	for _, name := range b.releases {
		rels = append(rels, releaseNamed(name))
	}

	slices.SortStableFunc(rels, func(a, b release) int {
		return cmp.Compare(releaseIndex(a.name), releaseIndex(b.name))
	})

	apps := make([]string, 0, len(b.tests))
	for _, test := range b.tests {
		apps = append(apps, appOf(test))
	}

	return job{
		Name:       releaseNames(rels, "-vm"),
		Label:      runtimeBuild + ", " + strings.Join(apps, ", "),
		Images:     imagesOf(rels),
		VM:         "1",
		Runtimes:   runtimeBuild,
		Run:        "^(" + strings.Join(b.tests, "|") + ")$",
		Expect:     b.key(),
		E2ETimeout: strconv.Itoa(buildE2ETimeout) + "m",
		Timeout:    len(rels)*buildE2ETimeout + 10,
		Minutes:    roundMinutes(jobMinutes + b.total()),
	}
}

// releaseIndex orders job names by their first release.
func releaseIndex(name string) int {
	for i, r := range releases {
		if strings.HasPrefix(name, r.name) {
			return i
		}
	}

	return len(releases)
}
