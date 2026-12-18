package resource

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

const KindPackage = "package"

type apt interface {
	Packages(ctx context.Context, names []string) ([]host.Package, error)
	InstallPackages(ctx context.Context, names []string) error
	MarkPackagesAuto(ctx context.Context, names []string) error
}

// units is what stops a service a package started by itself.
type units interface {
	StopUnit(ctx context.Context, name string) error
	DisableUnit(ctx context.Context, name string) error
}

type packageLists interface {
	UpdatePackageLists(ctx context.Context) error
}

// PackageLists fetches apt's lists for the packages of one apply, once and
// only for a package that has to be installed. Lists fetched a while ago may
// name versions the mirrors have dropped since.
type PackageLists struct {
	apt     packageLists
	fetched bool
}

func NewPackageLists(apt packageLists) *PackageLists {
	return &PackageLists{apt: apt}
}

func (l *PackageLists) update(ctx context.Context) error {
	if l.fetched {
		return nil
	}

	if err := l.apt.UpdatePackageLists(ctx); err != nil {
		return err //nolint:wrapcheck // The host's error says what failed, and the package's wrap says why.
	}

	l.fetched = true

	return nil
}

// Package is an apt package from the distro's repos that an instance needs
// beside its app. It is installed and marked as installed by hand, so that
// apt autoremove leaves it.
//
// brrito never removes a package. One that brrito installed goes back to apt as
// installed for another's sake once no instance needs it, and apt autoremove
// takes it when nothing else depends on it.
type Package struct {
	Name string `json:"-"`
	// InstalledByBrrito says brrito installed the package. That covers one that
	// apt held for another package's sake, which brrito installs by name and
	// so marks as installed by hand. A package that was installed by hand
	// before brrito is left as it is.
	//
	// Diff sets it when it finds the package missing or held for another's
	// sake, since Apply then installs it.
	InstalledByBrrito bool `json:"installed_by_brrito,omitzero"`

	// known is what the records said of the package before Diff: whether
	// brrito installed it. Apply goes back to it when someone installed the
	// package by hand since Diff.
	known bool
	// shared says another instance needs the package too, which keeps
	// Delete and Restore from handing it back.
	shared bool
	lists  *PackageLists
	// recorded marks a package built from state, which an apply never
	// installs.
	recorded bool
	apt      apt
	// stop is the unit Apply stops once it installed the package, and
	// units what stops it.
	stop  string
	units units
}

func NewPackage(apt apt, lists *PackageLists, name string, installedByBrrito bool) *Package {
	return &Package{
		Name:              name,
		InstalledByBrrito: installedByBrrito,
		known:             installedByBrrito,
		lists:             lists,
		apt:               apt,
	}
}

// LoadPackage builds a package from what state keeps of it.
func LoadPackage(apt apt, id string, attrs jsontext.Value) (*Package, error) {
	p := &Package{Name: id, recorded: true, apt: apt}

	if err := json.Unmarshal(attrs, p); err != nil {
		return nil, errors.Wrap(err, "could not read package from state: %s", id)
	}

	return p, nil
}

// Stops names a unit the package starts by itself and the instance has no
// use for. Apply stops it and keeps it from starting at boot, once, after it
// installed a package that was not on the machine. A package that was
// there, by hand or for another's sake, keeps its unit as its admin has it,
// and so does one brrito installed before: the admin may have started the
// unit since.
func (p *Package) Stops(units units, unit string) {
	p.units, p.stop = units, unit
}

// Share says whether another instance needs the package too.
func (p *Package) Share(shared bool) {
	p.shared = shared
}

func (p *Package) Kind() string {
	return KindPackage
}

func (p *Package) ID() string {
	return p.Name
}

func (p *Package) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(p)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode package: %s", p.Name)
	}

	return attrs, nil
}

// find asks dpkg and apt about the package. The host answers for each name
// it is given.
func (p *Package) find(ctx context.Context) (host.Package, error) {
	found, err := p.apt.Packages(ctx, []string{p.Name})
	if err != nil {
		return host.Package{}, errors.Wrap(err, "could not check package: %s", p.Name)
	}

	return found[0], nil
}

func (p *Package) Diff(ctx context.Context) (Change, error) {
	found, err := p.find(ctx)
	if err != nil {
		return Change{}, err
	}

	switch {
	case !found.Installed:
		p.InstalledByBrrito = true

		return Change{Action: ActionCreate}, nil

	case found.Auto:
		// apt autoremove would take it once what pulled it in goes.
		p.InstalledByBrrito = true

		return update([]Difference{{Field: "mark", Have: "auto", Want: "manual"}}), nil
	}

	return Change{Action: ActionNone}, nil
}

// Apply installs the package when it is missing, after it fetched apt's
// lists, and marks it as installed by hand when apt holds it for another's
// sake.
//
// A package that someone installed by hand since Diff is left as it is, and
// is no longer brrito's, so Attrs changes. The window between the check here
// and apt's run stays open.
func (p *Package) Apply(ctx context.Context) error {
	if p.recorded {
		return errors.New("could not install package %s: it is one state keeps, and no recipe asks for it", p.Name)
	}

	found, err := p.find(ctx)
	if err != nil {
		return err
	}

	if found.Installed && !found.Auto {
		p.InstalledByBrrito = p.known

		return nil
	}

	if !found.Installed {
		if err := p.lists.update(ctx); err != nil {
			return errors.Wrap(err, "could not install package: %s", p.Name)
		}
	}

	if err := p.apt.InstallPackages(ctx, []string{p.Name}); err != nil {
		return errors.Wrap(err, "could not install package: %s", p.Name)
	}

	if found.Installed || p.stop == "" {
		return nil
	}

	// The package's scripts started the unit a moment ago. A kill between
	// the install and here leaves it running, and the next apply finds the
	// package installed and leaves the unit to the admin.
	if err := p.units.StopUnit(ctx, p.stop); err != nil {
		return errors.Wrap(err, "could not stop the unit of package: %s", p.Name)
	}

	if err := p.units.DisableUnit(ctx, p.stop); err != nil {
		return errors.Wrap(err, "could not disable the unit of package: %s", p.Name)
	}

	return nil
}

// Stays is always true: brrito never removes a package, and Delete hands one
// that brrito installed back to apt.
func (p *Package) Stays(_ bool) bool {
	return true
}

// Claim says brrito installed the package since Diff found it missing, by
// another way than Apply, which then finds it installed and would take it
// for one someone installed by hand.
func (p *Package) Claim() {
	p.known = p.InstalledByBrrito
}

// Delete marks a package that brrito installed as installed for another's sake,
// unless another instance needs it. apt autoremove takes it once nothing
// depends on it. A purge does the same, and so does nothing to a package that
// someone installed by hand before brrito.
func (p *Package) Delete(ctx context.Context, _ bool) error {
	if !p.InstalledByBrrito || p.shared {
		return nil
	}

	found, err := p.find(ctx)
	if err != nil {
		return err
	}

	if !found.Installed || found.Auto {
		return nil
	}

	if err := p.apt.MarkPackagesAuto(ctx, []string{p.Name}); err != nil {
		return errors.Wrap(err, "could not hand back package: %s", p.Name)
	}

	return nil
}

type packageSnapshot struct {
	Installed bool `json:"installed"`
	Auto      bool `json:"auto,omitzero"`
}

func (p *Package) Snapshot(ctx context.Context) (jsontext.Value, error) {
	found, err := p.find(ctx)
	if err != nil {
		return nil, err
	}

	data, err := json.Marshal(packageSnapshot{Installed: found.Installed, Auto: found.Auto})
	if err != nil {
		return nil, errors.Wrap(err, "could not encode snapshot of package: %s", p.Name)
	}

	return data, nil
}

// Restore puts back the mark the package had. brrito never removes a package,
// so one that was missing or held for another's sake goes back to apt as
// held for another's sake, which is as close to missing as apt autoremove
// makes it. One that another instance needs by now stays as it is, as in
// Delete. That happens when a journal outlives its apply, after a kill or an
// undo that failed, and another instance installs since.
func (p *Package) Restore(ctx context.Context, data jsontext.Value) error {
	var snapshot packageSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return errors.Wrap(err, "could not read snapshot of package: %s", p.Name)
	}

	found, err := p.find(ctx)
	if err != nil {
		return err
	}

	manual := snapshot.Installed && !snapshot.Auto

	switch {
	case !found.Installed:
		return nil

	case manual && found.Auto:
		// An install of a package that is there only changes its mark.
		if err := p.apt.InstallPackages(ctx, []string{p.Name}); err != nil {
			return errors.Wrap(err, "could not restore package: %s", p.Name)
		}

	case !manual && !found.Auto && !p.shared:
		if err := p.apt.MarkPackagesAuto(ctx, []string{p.Name}); err != nil {
			return errors.Wrap(err, "could not restore package: %s", p.Name)
		}
	}

	return nil
}
