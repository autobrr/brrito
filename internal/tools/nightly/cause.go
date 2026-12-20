package main

import (
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/brrito/internal/recipetest"
)

// Causes of a failed cell. DESIGN.md asks that a download upstream took
// away does not read as a regression of brrito's.
const (
	causeUpstream = "upstream"
	causeBrrito   = "brrito"
)

// fetchSteps are the steps that download, pull or run apt: the machine
// step installs certificates and Podman, install and upgrade fetch the
// app, and the route step installs nginx.
var fetchSteps = []string{recipetest.StepMachine, recipetest.StepInstall, recipetest.StepUpgrade, recipetest.StepRoute}

// upstreamMarks are what brrito, apt, Podman and Go print when the far end
// or the network failed. Each is specific enough that brrito's own errors
// do not carry it. They are matched without regard to case, a line at a
// time.
var upstreamMarks = []string{
	// The store: internal/store's download. Its check of the hash is
	// checksumDiffers, since the same wrapper carries its own read errors.
	"the server answered",
	"the server sent nothing",
	// Podman: every pull error of the registry's starts here, a missing
	// manifest and a refused login among them, and a blob's fails so.
	"initializing source",
	"received unexpected http status",
	"toomanyrequests",
	"manifest unknown",
	// apt's errors. Its warnings, W:, can be in the output of a step that
	// failed for another reason.
	"e: failed to fetch",
	"some index files failed to download",
	"hash sum mismatch",
	"temporary failure resolving",
	"unable to connect to",
	"mirror sync in progress",
	"unable to fetch some archives",
	// Go's net/http and net, through the store and Podman.
	"connection reset by peer",
	"connection refused",
	"i/o timeout",
	"no such host",
	"tls handshake timeout",
	"network is unreachable",
	"client.timeout exceeded",
	"stream error",
	"unexpected eof",
	// The machine step's own wait for the internet.
	"the machine never reached",
}

// checksumDiffers is the store's refusal of a download whose hash is not
// the lock's.
var checksumDiffers = regexp.MustCompile(`sha256 is [0-9a-f]+, expected [0-9a-f]+`)

// loopback is an address on the machine itself, where a refused connection
// is an app that is not up: brrito's.
var loopback = regexp.MustCompile(`127\.0\.0\.1|localhost|\[::1\]`)

// brritoMarks are brrito's own failures in a step that fetches, whose
// detail can carry a network error that is not the cause: an app that did
// not come up after its install, and the upgrade step's check of what an
// unreachable registry does, which makes the pull fail on purpose.
var brritoMarks = []string{
	"did not become healthy",
	"unreachable, but not on the pull",
	"unreachable, where it has to fail",
	"a failed pull from",
}

// aptStatus is a 4xx or 5xx as apt prints a mirror's, ahead of the mirror's
// address: "502  Bad Gateway [IP: 151.101.2.132 80]". The store's statuses
// come after "the server answered", and the route step prints the codes it
// got from brrito's own proxy, which are no mirror's.
var aptStatus = regexp.MustCompile(`\b[45]\d\d\s+[A-Za-z][A-Za-z -]*\[IP: `)

// cause says whose a failure is. A failure in a step that fetches, with an
// error of the network, a 4xx or 5xx, or a hash that differs, is
// upstream's. Anything else is brrito's, a failure outside the steps among
// them, since nothing says it was not.
func cause(step, detail string) string {
	if !slices.Contains(fetchSteps, step) {
		return causeBrrito
	}

	lower := strings.ToLower(detail)

	// The store's refusal to download without certificates is the
	// machine's, which the machine step should have readied.
	if strings.Contains(lower, "no ca certificates") {
		return causeBrrito
	}

	if slices.ContainsFunc(brritoMarks, func(mark string) bool { return strings.Contains(lower, mark) }) {
		return causeBrrito
	}

	if checksumDiffers.MatchString(detail) || aptStatus.MatchString(detail) {
		return causeUpstream
	}

	for line := range strings.SplitSeq(lower, "\n") {
		if loopback.MatchString(line) {
			continue
		}

		if slices.ContainsFunc(upstreamMarks, func(mark string) bool { return strings.Contains(line, mark) }) {
			return causeUpstream
		}
	}

	return causeBrrito
}
