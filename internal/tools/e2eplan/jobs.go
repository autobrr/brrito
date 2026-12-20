package main

// job is one e2e job of the matrix the ci workflow's e2e job reads. It runs
// the tests of its runtimes on each of its images, one after the other.
type job struct {
	// Name and Label make the job's name: e2e (<name>, <label>).
	Name  string `json:"name"`
	Label string `json:"label"`
	// Images are the Incus images, by spaces.
	Images string `json:"images"`
	// VM is 1 for a job of virtual machines.
	VM string `json:"vm,omitempty"`
	// Runtimes are the values of E2E_RUNTIME, by spaces.
	Runtimes string `json:"runtimes"`
	// Builder is E2E_BUILDER, empty for the host builder.
	Builder string `json:"builder,omitempty"`
	// Recipes is E2E_RECIPES, which holds the run to the tests that list one.
	Recipes string `json:"recipes,omitempty"`
	// Run holds the run to the tests it matches, as go test -run reads it.
	Run string `json:"run,omitempty"`
	// Expect is E2E_EXPECT: tests that each have to pass on every image.
	Expect string `json:"expect,omitempty"`
	// E2ETimeout is E2E_TIMEOUT, the limit of one image's run. Empty leaves
	// the Makefile's.
	E2ETimeout string `json:"e2e_timeout,omitempty"`
	// Timeout is the job's limit in minutes. It is above the sum of its
	// images' limits, so a test that hangs ends with go's stack dump and
	// not with the job cut off.
	Timeout int `json:"timeout"`
	// Minutes is what the job is expected to take, for the summary.
	Minutes float64 `json:"minutes"`
}

// release is one release the suite runs on.
type release struct {
	name  string
	image string
	// quadlet reports whether the release's Podman reads a Quadlet file,
	// which the container runtime needs. A release without one runs only
	// the container runtime's refusal.
	quadlet bool
}

var releases = []release{
	{name: "debian-12", image: "images:debian/12"},
	{name: "debian-13", image: "images:debian/13", quadlet: true},
	{name: "ubuntu-22.04", image: "images:ubuntu/22.04"},
	{name: "ubuntu-24.04", image: "images:ubuntu/24.04", quadlet: true},
	{name: "ubuntu-26.04", image: "images:ubuntu/26.04", quadlet: true},
}

func releaseNamed(name string) release {
	for _, r := range releases {
		if r.name == name {
			return r
		}
	}

	return release{name: name}
}

// The engine matrix a pull request runs when it changes the engine: native
// on Debian 13 and on Ubuntu 22.04, the oldest Ubuntu, where a version that
// wants a newer library fails first; container on Ubuntu 24.04; and in the
// Debian 13 VM only the test that needs a kernel of its own.
//
// Debian 12 and Ubuntu 22.04 have no Podman that reads a Quadlet file. Their
// container runtime is the refusal alone, a minute of tests, so it runs in
// the native job of the release.
//
// timeout is above the time `make e2e` gives the tests of one runtime, 45
// minutes, twice over for a job of two runtimes. Minutes are the jobs of
// #100, with three tests at a time.
var engineJobs = []job{
	{Name: "debian-13", Label: "native", Images: "images:debian/13", Runtimes: "native", Timeout: 50, Minutes: 10.4},
	{Name: "ubuntu-22.04", Label: "native, container", Images: "images:ubuntu/22.04", Runtimes: "native container", Timeout: 95, Minutes: 14.1},
	{
		Name: "debian-13-vm", Label: "native, kernel", Images: "images:debian/13", VM: "1", Runtimes: "native", Timeout: 50, Minutes: 2.1,
		Run: "^TestHostIsolated$", Expect: "TestHostIsolated",
	},
	{Name: "ubuntu-24.04", Label: "container", Images: "images:ubuntu/24.04", Runtimes: "container", Timeout: 50, Minutes: 9.0},
}

// engineCovers reports whether a job of engineJobs runs the whole suite of
// a runtime on a release, so that a recipe's job need not.
func engineCovers(runtime, release string) bool {
	switch runtime {
	case runtimeNative:
		return release == "debian-13" || release == "ubuntu-22.04"
	case runtimeContainer:
		return release == "ubuntu-24.04" || release == "ubuntu-22.04"
	default:
		return false
	}
}

// The whole matrix but the builds, which the nightly runs: every runtime on
// every release, and the native and container runtimes in a VM too.
var nightlyJobs = []job{
	{Name: "debian-12", Label: "native, container", Images: "images:debian/12", Runtimes: "native container", Timeout: 95, Minutes: 15},
	{Name: "debian-13", Label: "native", Images: "images:debian/13", Runtimes: "native", Timeout: 50, Minutes: 10.4},
	{Name: "ubuntu-22.04", Label: "native, container", Images: "images:ubuntu/22.04", Runtimes: "native container", Timeout: 95, Minutes: 14.1},
	{Name: "ubuntu-24.04", Label: "native", Images: "images:ubuntu/24.04", Runtimes: "native", Timeout: 50, Minutes: 12},
	{Name: "ubuntu-26.04", Label: "native", Images: "images:ubuntu/26.04", Runtimes: "native", Timeout: 50, Minutes: 12},
	{Name: "debian-13-vm", Label: "native", Images: "images:debian/13", VM: "1", Runtimes: "native", Timeout: 50, Minutes: 20},
	{Name: "debian-13", Label: "container", Images: "images:debian/13", Runtimes: "container", Timeout: 50, Minutes: 9},
	{Name: "ubuntu-24.04", Label: "container", Images: "images:ubuntu/24.04", Runtimes: "container", Timeout: 50, Minutes: 9},
	{Name: "ubuntu-26.04", Label: "container", Images: "images:ubuntu/26.04", Runtimes: "container", Timeout: 50, Minutes: 9},
	{Name: "debian-13-vm", Label: "container", Images: "images:debian/13", VM: "1", Runtimes: "container", Timeout: 50, Minutes: 15},
}

// Packing a recipe's releases into jobs. A job takes about a minute and a
// half before its first test: the checkout, Incus and the build of brrito.
// Each release then takes most of a minute before its first test, and three
// tests run at a time, as `make e2e` runs them.
const (
	jobMinutes        = 1.5
	releaseMinutes    = 0.8
	parallelTests     = 3
	recipeJobCap      = 10.0
	recipeE2ETimeout  = 20
	defaultTestMinute = 1.0
)

// testMinutes is what a test takes on one release, by runtime, from the
// jobs of #100 on Debian 13 and Ubuntu 22.04 natively and Ubuntu 24.04 in
// containers. A test of both runtimes is its prebuilt subtest natively and
// its image subtest in containers. The plan only packs jobs by it, so a test
// left out takes defaultTestMinute.
var testMinutes = map[string]map[string]float64{
	"TestApply":                {runtimeNative: 0.6},
	"TestApplyImage":           {runtimeContainer: 0.9},
	"TestAutobrr":              {runtimeNative: 0.7, runtimeContainer: 1.0},
	"TestCaddy":                {runtimeNative: 0.7},
	"TestCaddyTLS":             {runtimeNative: 0.6},
	"TestDeluge":               {runtimeContainer: 2.5},
	"TestFreshMachine":         {runtimeNative: 1.6},
	"TestFreshMachineCaddy":    {runtimeNative: 1.4},
	"TestHostApt":              {runtimeNative: 0.6},
	"TestHostIsolated":         {runtimeNative: 0.6},
	"TestHostIsolatedUnnested": {runtimeNative: 0.2},
	"TestHostPodman":           {runtimeContainer: 1.5},
	"TestHostUsers":            {runtimeNative: 0.2},
	"TestInit":                 {runtimeNative: 0.7},
	"TestInstallScript":        {runtimeNative: 0.4},
	"TestLocalPort":            {runtimeNative: 0.4, runtimeContainer: 0.7},
	"TestNginx":                {runtimeNative: 0.6},
	"TestNoCACertificates":     {runtimeNative: 0.7},
	"TestPodman":               {runtimeContainer: 0.9},
	"TestProwlarr":             {runtimeNative: 0.8, runtimeContainer: 1.3},
	"TestQbittorrent":          {runtimeNative: 1.6, runtimeContainer: 2.3},
	"TestQui":                  {runtimeNative: 0.3, runtimeContainer: 0.7},
	"TestRadarr":               {runtimeNative: 0.7, runtimeContainer: 1.1},
	"TestRoute":                {runtimeNative: 0.9},
	"TestRouteApps":            {runtimeNative: 1.5},
	"TestRouteAppsCaddy":       {runtimeNative: 1.4},
	"TestRoutePHP":             {runtimeNative: 0.7},
	"TestRoutePHPCaddy":        {runtimeNative: 0.8},
	"TestRtorrent":             {runtimeNative: 0.5, runtimeContainer: 0.9},
	"TestRutorrent":            {runtimeNative: 1.1, runtimeContainer: 1.9},
	"TestSonarr":               {runtimeNative: 0.7, runtimeContainer: 1.1},
	"TestSwitchProxy":          {runtimeNative: 2.5},
	"TestTLS":                  {runtimeNative: 1.5},
	"TestTransmission":         {runtimeNative: 0.7},
	"TestUpgrade":              {runtimeNative: 3.1, runtimeContainer: 2.7},
	"TestVersion":              {runtimeNative: 0.2},
}

// catalogRecipeMinutes is what a catalog test takes for each recipe it is
// held to, on top of its machine, up to what it takes for all of them.
const (
	catalogMinutes       = 0.5
	catalogRecipeMinutes = 0.4
)

func minutesOf(t *suiteTest, runtime string, held int) float64 {
	full, ok := testMinutes[t.Name][runtime]
	if !ok {
		full = defaultTestMinute
	}

	if t.Catalog {
		return min(full, catalogMinutes+catalogRecipeMinutes*float64(held))
	}

	return full
}
