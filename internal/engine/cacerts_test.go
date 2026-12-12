package engine

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/internal/resource"
	"github.com/autobrr/brrito/internal/state"
	"github.com/autobrr/brrito/internal/store"
	"github.com/autobrr/brrito/pkg/errors"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const caCertificates = "ca-certificates"

var (
	demo2Key     = state.Key{Owner: "ze0s", Name: "demo2"}
	demo2Request = Request{Recipe: "demo", Owner: "ze0s", Name: "demo2"}
)

// certStore fails a download on a machine without CA certificates, as the
// real store does there.
type certStore struct {
	artifactStore

	apt *host.Fake
	// adds counts the downloads that were tried.
	adds int
}

func (s *certStore) Add(ctx context.Context, a store.Artifact) (string, error) {
	s.adds++

	found, err := s.apt.Packages(ctx, []string{caCertificates})
	if err != nil {
		return "", err
	}

	if !found[0].Installed {
		return "", errors.New("could not download: %s: x509: certificate signed by unknown authority", a.URL)
	}

	return s.artifactStore.Add(ctx, a)
}

// newBareEngine returns an engine on a minimal image: no CA certificates,
// and mirrors that offer them.
func newBareEngine(t *testing.T) (*Engine, *host.Fake, *state.Repo, *certStore) {
	t.Helper()

	e, f, repo := newEngine(t)
	f.RemovePackage(caCertificates)
	f.AddMirrorPackage(caCertificates, "openssl")
	f.AddMirrorPackage("openssl")
	f.OnHTTP(func(string) (int, error) { return 200, nil })

	artifacts := &certStore{artifactStore: e.store, apt: f}
	e.store = artifacts

	return e, f, repo, artifacts
}

// brrito installs the CA certificates it checks a download against, for a
// recipe that lists no package at all, and before the download.
func TestInstall_CACertificates(t *testing.T) {
	e, f, repo, artifacts := newBareEngine(t)

	plan, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	assert.Equal(t, []string{"create package ca-certificates", "create artifact " + demoLink}, summary(plan)[:2])
	assert.Equal(t, 1, artifacts.adds)
	assert.Equal(t, map[string]string{caCertificates: "manual", "openssl": "auto"}, marks(t, f, caCertificates, "openssl"))
	assert.Equal(t, map[string]string{caCertificates: `{"installed_by_brrito":true}`}, packageAttrs(t, repo, demoKey))

	// The next instance of the same run finds them there, and knows from
	// the first that brrito installed them.
	plan, err = e.Install(t.Context(), demo2Request)
	require.NoError(t, err)

	assert.Equal(t, "none package ca-certificates", summary(plan)[0])
	assert.Equal(t, packageAttrs(t, repo, demoKey), packageAttrs(t, repo, demo2Key))

	// They are a package of each instance, so they stay for as long as
	// one needs them, and the last one hands them back.
	require.NoError(t, e.Remove(t.Context(), demoKey, true))
	assert.Equal(t, map[string]string{caCertificates: "manual"}, marks(t, f, caCertificates))

	require.NoError(t, e.Remove(t.Context(), demo2Key, true))
	assert.Equal(t, map[string]string{caCertificates: "auto"}, marks(t, f, caCertificates))
}

// Certificates that someone installed by hand are theirs, and stay so when
// the last instance goes.
func TestInstall_CACertificates_ByHand(t *testing.T) {
	e, f, repo := newEngine(t)
	healthy(f)

	plan, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)

	assert.Equal(t, "none package ca-certificates", summary(plan)[0])
	assert.Equal(t, map[string]string{caCertificates: `{}`}, packageAttrs(t, repo, demoKey))

	// No apt run at all.
	assert.Empty(t, f.Commands())

	require.NoError(t, e.Remove(t.Context(), demoKey, true))
	assert.Equal(t, map[string]string{caCertificates: "manual"}, marks(t, f, caCertificates))
}

// Without the package and without a mirror that has it, the install fails
// on the package by name, and tries no download.
func TestInstall_CACertificates_NotOnTheMirrors(t *testing.T) {
	e, f, repo := newEngine(t)
	f.RemovePackage(caCertificates)

	artifacts := &certStore{artifactStore: e.store, apt: f}
	e.store = artifacts

	_, err := e.Install(t.Context(), demoRequest)
	require.ErrorContains(t, err, "could not install package: ca-certificates")
	assert.NotContains(t, err.Error(), "x509")

	assert.Zero(t, artifacts.adds)
	assertNotInstalled(t, f, repo)
}

// An instance that an older brrito installed has no record of the package.
// The next apply records it, and leaves the app running.
func TestInstall_CACertificates_FromOlderBrrito(t *testing.T) {
	tests := []struct {
		name string
		// auto has apt hold the package for another's sake, as on a
		// machine where curl pulled it in.
		auto      bool
		wantStep  string
		wantAttrs string
		// wantChanges is whether the plan has anything to do.
		wantChanges bool
	}{
		{name: "installed_by_hand", wantStep: "none package ca-certificates", wantAttrs: `{}`},
		{name: "held_auto", auto: true, wantStep: "update package ca-certificates", wantAttrs: `{"installed_by_brrito":true}`, wantChanges: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, repo := newEngine(t)
			healthy(f)
			f.PutPackage(caCertificates, tt.auto)

			_, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			instance, err := repo.FindByKey(demoKey)
			require.NoError(t, err)

			instance.Resources = slices.DeleteFunc(instance.Resources, func(r state.Resource) bool { return r.Kind == resource.KindPackage })
			require.NoError(t, repo.Store(instance))

			// The install above took a package held auto over, which the
			// older brrito did not.
			f.PutPackage(caCertificates, tt.auto)

			plan, err := e.Install(t.Context(), demoRequest)
			require.NoError(t, err)

			assert.Equal(t, tt.wantStep, summary(plan)[0])
			assert.Equal(t, tt.wantChanges, plan.Changes())
			assert.Equal(t, map[string]string{caCertificates: tt.wantAttrs}, packageAttrs(t, repo, demoKey))
			assert.Equal(t, map[string]string{caCertificates: "manual"}, marks(t, f, caCertificates))

			// A mark in apt's records is nothing the app runs on.
			assert.Equal(t, 1, f.Unit(demoUnit).Starts)
			assert.Equal(t, "package ca-certificates", recorded(t, repo)[0])
		})
	}
}

func TestPlan_CACertificates(t *testing.T) {
	tests := []struct {
		name   string
		recipe string
		req    Request
		want   []string
	}{
		{
			name:   "before_the_packages_of_the_recipe",
			recipe: toolRecipe,
			req:    toolRequest,
			want:   []string{"package ca-certificates", "package jq", "package tree"},
		},
		{
			// A recipe whose app needs them lists them, and they stay
			// where it lists them, once.
			name:   "listed_by_the_recipe",
			recipe: strings.Replace(toolRecipe, `["jq", "tree"]`, `["jq", "ca-certificates", "tree"]`, 1),
			req:    toolRequest,
			want:   []string{"package jq", "package ca-certificates", "package tree"},
		},
		{
			name:   "a_build_from_a_url",
			recipe: toolRecipe,
			req:    Request{Recipe: "tool", Owner: "ze0s", URL: "https://example.com/tool.tar.gz", SHA256: testSHA256},
			want:   []string{"package ca-certificates", "package jq", "package tree"},
		},
		{
			// A file on the machine is copied, and no server is asked.
			name:   "a_build_from_a_file",
			recipe: toolRecipe,
			req:    Request{Recipe: "tool", Owner: "ze0s", URL: "/srv/tool.tar.gz", SHA256: testSHA256},
			want:   []string{"package jq", "package tree"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, _ := newToolEngine(t)
			e.recipes = toolCatalog(t, tt.recipe)

			plan, err := e.Plan(t.Context(), tt.req)
			require.NoError(t, err)

			var packages []string

			for _, step := range plan.Steps {
				if step.Kind == resource.KindPackage {
					packages = append(packages, step.Kind+" "+step.ID)
				}
			}

			assert.Equal(t, tt.want, packages)
		})
	}
}

// An instance that moves from a download to a file on the machine lets go
// of the package, as it does of one its recipe drops.
func TestInstall_CACertificates_BuildFromAFile(t *testing.T) {
	e, f, repo, _ := newBareEngine(t)

	_, err := e.Install(t.Context(), demoRequest)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{caCertificates: "manual"}, marks(t, f, caCertificates))

	plan, err := e.Install(t.Context(), Request{Recipe: "demo", Owner: "ze0s", URL: "/srv/demo.tar.gz", SHA256: testSHA256})
	require.NoError(t, err)

	assert.Contains(t, summary(plan), "keep package ca-certificates")
	assert.Empty(t, packageAttrs(t, repo, demoKey))
	assert.Equal(t, map[string]string{caCertificates: "auto"}, marks(t, f, caCertificates))
	assert.Equal(t, host.UnitActive, f.Unit(demoUnit).Active)
}
