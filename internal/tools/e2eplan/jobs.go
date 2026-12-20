package main

// job is one e2e job of the matrix the ci workflow's e2e job reads. It runs
// the tests of its runtimes on each of its images, one after the other.
type job struct {
	// Name and Label make the job's name: e2e (<name>, <label>).
	Name  string `json:"name"`
	Label string `json:"label"`
	// Runner is the runner the job runs on. Empty is ubuntu-24.04, on amd64.
	Runner string `json:"runner,omitempty"`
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
// #107, with three tests at a time and TestRecipe in each.
var engineJobs = []job{
	{Name: "debian-13", Label: "native", Images: "images:debian/13", Runtimes: "native", Timeout: 50, Minutes: 14.7},
	{Name: "ubuntu-22.04", Label: "native, container", Images: "images:ubuntu/22.04", Runtimes: "native container", Timeout: 95, Minutes: 12.6},
	{
		Name: "debian-13-vm", Label: "native, kernel", Images: "images:debian/13", VM: "1", Runtimes: "native", Timeout: 50, Minutes: 2.3,
		Run: "^TestHostIsolated$", Expect: "TestHostIsolated",
	},
	{Name: "ubuntu-24.04", Label: "container", Images: "images:ubuntu/24.04", Runtimes: "container", Timeout: 50, Minutes: 11.7},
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
//
// One column runs on arm64, on GitHub's arm64 runner for public
// repositories: the native and container runtimes on Debian 13, in system
// containers. Every lock pins arm64 artifacts and image digests, and this is
// what runs them. No VM and no build on arm64: the runner gives no KVM to
// rely on, and the builds repo builds arm64 on its own.
//
// Minutes of the jobs #107 ran are measured. Debian 12's is taken to be
// Ubuntu 22.04's, the job of the same shape. The others are #100's with
// what TestRecipe added to the measured ones, about 4 minutes natively and
// 3 in containers, and the arm64 jobs are taken to be Debian 13's on amd64.
var nightlyJobs = []job{
	{Name: "debian-12", Label: "native, container", Images: "images:debian/12", Runtimes: "native container", Timeout: 95, Minutes: 13},
	{Name: "debian-13", Label: "native", Images: "images:debian/13", Runtimes: "native", Timeout: 50, Minutes: 14.7},
	{Name: "ubuntu-22.04", Label: "native, container", Images: "images:ubuntu/22.04", Runtimes: "native container", Timeout: 95, Minutes: 12.6},
	{Name: "ubuntu-24.04", Label: "native", Images: "images:ubuntu/24.04", Runtimes: "native", Timeout: 50, Minutes: 16},
	{Name: "ubuntu-26.04", Label: "native", Images: "images:ubuntu/26.04", Runtimes: "native", Timeout: 50, Minutes: 16},
	{Name: "debian-13-vm", Label: "native", Images: "images:debian/13", VM: "1", Runtimes: "native", Timeout: 50, Minutes: 24},
	{Name: "debian-13", Label: "container", Images: "images:debian/13", Runtimes: "container", Timeout: 50, Minutes: 11.7},
	{Name: "ubuntu-24.04", Label: "container", Images: "images:ubuntu/24.04", Runtimes: "container", Timeout: 50, Minutes: 11.7},
	{Name: "ubuntu-26.04", Label: "container", Images: "images:ubuntu/26.04", Runtimes: "container", Timeout: 50, Minutes: 11.7},
	{Name: "debian-13-vm", Label: "container", Images: "images:debian/13", VM: "1", Runtimes: "container", Timeout: 50, Minutes: 18},
	{Name: "debian-13-arm64", Label: "native", Runner: armRunner, Images: "images:debian/13", Runtimes: "native", Timeout: 50, Minutes: 14.7},
	{Name: "debian-13-arm64", Label: "container", Runner: armRunner, Images: "images:debian/13", Runtimes: "container", Timeout: 50, Minutes: 11.7},
}

// armRunner is GitHub's standard arm64 runner, free for a public
// repository and of the same size as ubuntu-24.04.
const armRunner = "ubuntu-24.04-arm"

// Packing a recipe's releases into jobs. A job takes about a minute and a
// half before its first test: the checkout, Incus and the build of brrito.
// Each release then takes most of a minute before its first test, and three
// tests run at a time, as `make e2e` runs them.
//
// recipeJobCap is about ten minutes. The half minute over it keeps the two
// releases of a job for a common bump, such as Sonarr's at 4.3 minutes a
// release, from being split into single-release jobs for a tenth of a
// minute of estimate.
const (
	jobMinutes        = 1.5
	releaseMinutes    = 0.8
	parallelTests     = 3
	recipeJobCap      = 10.5
	recipeE2ETimeout  = 20
	defaultTestMinute = 1.0
)

// testMinutes is what a test takes on one release, by runtime, from the
// jobs of #100 on Debian 13 and Ubuntu 22.04 natively and Ubuntu 24.04 in
// containers. A test of both runtimes is its prebuilt subtest natively and
// its image subtest in containers, and a catalog test is its subtest of one
// recipe. The plan only packs jobs by it, so a test left out takes
// defaultTestMinute.
//
// TestRecipe's row is the mean of its subtests, for a recipe that
// recipeMinutes does not list yet.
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
	"TestJellyfin":             {runtimeNative: 1.3, runtimeContainer: 1.6},
	"TestLocalPort":            {runtimeNative: 0.4, runtimeContainer: 0.7},
	"TestNginx":                {runtimeNative: 0.6},
	"TestNoCACertificates":     {runtimeNative: 0.7},
	"TestPodman":               {runtimeContainer: 0.9},
	"TestProwlarr":             {runtimeNative: 0.8, runtimeContainer: 1.3},
	"TestQbittorrent":          {runtimeNative: 1.6, runtimeContainer: 2.3},
	"TestQui":                  {runtimeNative: 0.3, runtimeContainer: 0.7},
	"TestRadarr":               {runtimeNative: 0.7, runtimeContainer: 1.1},
	"TestRecipe":               {runtimeNative: 0.9, runtimeContainer: 1.2},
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
	"TestVersion":              {runtimeNative: 0.2},
}

// recipeMinutes is what one subtest of TestRecipe takes, by runtime and
// recipe, since the life cycle of Sonarr takes four times Caddy's. Native
// is the mean of #107's jobs on Debian 13 and Ubuntu 22.04, container its
// job on Ubuntu 24.04, each with three tests at a time.
var recipeMinutes = map[string]map[string]float64{
	runtimeNative: {
		"autobrr": 0.9, "caddy": 0.3, "prowlarr": 1.1, "qbittorrent": 0.6, "qui": 0.9,
		"radarr": 0.9, "rtorrent": 0.4, "rutorrent": 1.2, "sonarr": 1.4, "transmission": 0.9,
	},
	runtimeContainer: {
		"autobrr": 1.0, "deluge": 1.2, "prowlarr": 1.8, "qbittorrent": 1.2, "qui": 0.9,
		"radarr": 1.5, "rtorrent": 0.6, "sonarr": 1.7,
	},
}

// subtestMinutes is what the subtest of one recipe of a catalog test takes.
func subtestMinutes(t *suiteTest, runtime, recipe string) float64 {
	if m, ok := recipeMinutes[runtime][recipe]; ok && t.EachSource {
		return m
	}

	return minutesOf(t, runtime)
}

func minutesOf(t *suiteTest, runtime string) float64 {
	if m, ok := testMinutes[t.Name][runtime]; ok {
		return m
	}

	return defaultTestMinute
}
