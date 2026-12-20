package main

// A change to this file runs every build job, which is how a pull request
// shows that the build jobs it packs differently still pass.

// buildRun is one test of the build runtime on one release.
type buildRun struct {
	minutes float64
	// last is the subtest of the test's last build, or of a step that runs
	// only once that build passed. Every other test skips in a build run,
	// and a test stops early where its builder does not run, so the run
	// expects it to pass.
	last string
}

// hostBuilds holds every test of the build runtime on the host builder, by
// the releases it builds on, in a VM. A release a test is not listed for is
// one where the recipe's host build does not run, and a unit test holds the
// two to each other. Minutes are the jobs of #100. Deluge on Debian 13 had
// not run in CI and is guessed from Ubuntu 26.04, which also compiles one
// libtorrent line.
var hostBuilds = map[string]map[string]buildRun{
	"TestQbittorrentBuild": {
		"debian-13":    {minutes: 22.1, last: "upgrade"},
		"ubuntu-26.04": {minutes: 16.1, last: "upgrade"},
	},
	"TestRtorrentBuild": {
		"debian-12":    {minutes: 6.3, last: "upgrade"},
		"debian-13":    {minutes: 16.0, last: "upgrade"},
		"ubuntu-22.04": {minutes: 7.1, last: "upgrade"},
		"ubuntu-24.04": {minutes: 11.6, last: "upgrade"},
		"ubuntu-26.04": {minutes: 12.1, last: "upgrade"},
	},
	// The releases of delugeEveryLine compile both libtorrent lines, and the
	// others one, whose last step is the install.
	"TestDelugeBuild": {
		"debian-12":    {minutes: 12.5, last: "line"},
		"debian-13":    {minutes: 7.6, last: "install"},
		"ubuntu-22.04": {minutes: 13.6, last: "line"},
		"ubuntu-24.04": {minutes: 12.6, last: "line"},
		"ubuntu-26.04": {minutes: 7.6, last: "install"},
	},
	"TestTransmissionBuild": {
		"debian-12":    {minutes: 2.9, last: "remove"},
		"debian-13":    {minutes: 4.2, last: "remove"},
		"ubuntu-22.04": {minutes: 3.2, last: "remove"},
		"ubuntu-24.04": {minutes: 3.0, last: "remove"},
		"ubuntu-26.04": {minutes: 3.2, last: "remove"},
	},
}

// containerBuilds holds the tests of the build runtime on the container
// builder, which the e2e-build workflow runs once a week on Debian 13. A
// pull request runs one when it changes a build entry only that builder
// makes, such as qBittorrent's Qt. The container builder takes more than
// twice as long as the host, and compiles Qt too. Deluge builds on the host
// alone.
var containerBuilds = map[string]buildRun{
	"TestQbittorrentBuild":  {minutes: 60, last: "upgrade"},
	"TestRtorrentBuild":     {minutes: 35, last: "upgrade"},
	"TestTransmissionBuild": {minutes: 10, last: "remove"},
}

// containerBuildRelease is the release the container builder runs on, as in
// the e2e-build workflow.
const containerBuildRelease = "debian-13"

// Packing the build tests of a release into jobs. A VM job takes about a
// minute and a half outside its tests, and a job holds 25 minutes, so that
// a new built app is one more job and not a longer wait. Each image's run
// gets buildE2ETimeout, well above a full job.
const (
	buildJobCap     = 25.0
	buildE2ETimeout = 45
	// newBuildMinutes is what a build test missing from hostBuilds is
	// taken to need on a release, until it has been measured.
	newBuildMinutes = 15.0
	// containerBuildTimeout is the limit of a container build's run, as the
	// e2e-build workflow gives it.
	containerBuildTimeout = 90
)
