package resource

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/autobrr/brrito/internal/host"
	"github.com/autobrr/brrito/pkg/errors"
)

const (
	KindProxyFile    = "proxy_file"
	KindDisabledSite = "disabled_site"
)

type proxyServer interface {
	UnitState(ctx context.Context, name string) (host.UnitState, error)
	ReloadUnit(ctx context.Context, name string) error
	Run(ctx context.Context, cmd host.Command) (host.Result, error)
}

type proxyFiles interface {
	fileFiles

	Rename(oldname, newname string) error
}

// ProxyCheck is how a kind of proxy checks its config.
type ProxyCheck struct {
	// Command has the proxy read its whole config. It exits with an error,
	// and says why, for a config that would not load.
	Command host.Command
	// Refusal picks what is wrong with the config out of what the command
	// printed as it failed, for a proxy that prints more than that. With
	// none, all it printed is what is wrong.
	Refusal func(output string) string
}

// Test has the proxy read its whole config, and fails with what the proxy
// said for one that would not load. what names what the config is tested
// with, for the error. A check with no command tests nothing.
func (c ProxyCheck) Test(ctx context.Context, server proxyServer, what string) error {
	return checkConfig(ctx, server, c, what)
}

// refusal is what the proxy said is wrong with its config.
func (c ProxyCheck) refusal(output string) string {
	if c.Refusal == nil {
		return strings.TrimSpace(output)
	}

	return c.Refusal(output)
}

// program is the proxy that is asked, for an error.
func (c ProxyCheck) program() string {
	return filepath.Base(c.Command.Name)
}

// refusedError is a config the proxy would not load.
type refusedError struct {
	// program is the proxy that was asked, what names the change that was
	// tested, and output is what the proxy said.
	program, what, output string
}

func (e *refusedError) Error() string {
	return e.program + " refuses its config with " + e.what + ": " + e.output
}

// isRefused reports whether an error is the proxy refusing its config, and
// not brrito failing to ask it.
func isRefused(err error) bool {
	_, ok := errors.AsType[*refusedError](err)

	return ok
}

// checkConfig has the proxy read its whole config with the command its kind
// gives for that, and returns a *refusedError when the config would not
// load. what names the change, for the error.
//
// A machine can have the unit and no proxy: `apt remove nginx` leaves the
// unit, which is nginx-common's, until an autoremove. Nothing reads the
// config then, and there is nothing to test. A resource from state whose
// proxy this brrito does not know has no command, and nothing to test with.
func checkConfig(ctx context.Context, server proxyServer, check ProxyCheck, what string) error {
	if check.Command.Name == "" {
		return nil
	}

	program := check.program()

	res, err := server.Run(ctx, check.Command)

	switch {
	case err == nil, errors.Is(err, fs.ErrNotExist):
		return nil
	default:
		if _, exited := errors.AsType[*host.ExitError](err); exited {
			return &refusedError{program: program, what: what, output: check.refusal(res.Stderr)}
		}

		return errors.Wrap(err, "could not test the config of %s", program)
	}
}

// settle has the proxy take a change to its config: it tests the config,
// and reloads a unit that runs. what names the change, for the error.
//
// A machine whose proxy is gone has nothing that reads the config, and a
// unit that does not run reads it when it starts.
//
// A proxy this brrito does not know has no command to test its config with,
// so the reload is the first to read it. One that fails is then the config
// refused, by the unit, which is the one name brrito has for that proxy.
func settle(ctx context.Context, server proxyServer, check ProxyCheck, unit, what string) error {
	state, err := server.UnitState(ctx, unit)
	if err != nil {
		return errors.Wrap(err, "could not check unit: %s", unit)
	}

	if !state.Exists {
		return nil
	}

	if err := checkConfig(ctx, server, check, what); err != nil {
		return err
	}

	if state.Active != host.UnitActive {
		return nil
	}

	if err := server.ReloadUnit(ctx, unit); err != nil {
		if check.Command.Name != "" {
			return errors.Wrap(err, "could not have %s take %s", check.program(), what)
		}

		// A reload that was cut short says nothing of the config.
		if ctx.Err() != nil {
			return errors.Wrap(err, "could not have %s take %s", unit, what)
		}

		return &refusedError{program: unit, what: what, output: err.Error()}
	}

	return nil
}

// ProxyFile is a file of a proxy's config that brrito writes whole: the
// server that holds the routes, a route, or the logins. What brrito writes is
// tested by the proxy before the proxy is told to read it, and taken back
// when the proxy refuses it, so brrito never leaves a config that does not
// load.
type ProxyFile struct {
	// Unit is the unit the proxy runs as.
	Unit string `json:"unit"`
	// File is the file as state keeps it.
	File *File `json:"file"`

	// check has the proxy read its whole config. State keeps none: the
	// kind of proxy that runs as Unit gives it.
	check ProxyCheck
	// reread has Apply tell the proxy of a file that is as it should be.
	reread bool

	server proxyServer
}

// Reread has the next Apply tell the proxy of the file even when it is as
// it should be. An apply that was killed may have written the file and
// never told the proxy, and nothing on the machine says which.
func (p *ProxyFile) Reread() {
	p.reread = true
}

// NewProxyFile builds a file of the config of the proxy that runs as unit,
// which reads its whole config when it is run as check.
func NewProxyFile(files fileFiles, server proxyServer, check ProxyCheck, unit, path string, content []byte, perm Perm, owner Owner) *ProxyFile {
	return &ProxyFile{Unit: unit, File: NewFile(files, path, content, ModeManaged, perm, owner), check: check, server: server}
}

// LoadProxyFile builds a file of the proxy's from what state keeps of it.
// State keeps the unit, and checkOf gives the command that has the proxy
// that runs as it check its config.
func LoadProxyFile(files fileFiles, server proxyServer, checkOf func(unit string) ProxyCheck, id string, attrs jsontext.Value) (*ProxyFile, error) {
	var recorded struct {
		Unit string         `json:"unit"`
		File jsontext.Value `json:"file"`
	}

	if err := json.Unmarshal(attrs, &recorded); err != nil {
		return nil, errors.Wrap(err, "could not read proxy file from state: %s", id)
	}

	file, err := LoadFile(files, id, recorded.File)
	if err != nil {
		return nil, err
	}

	return &ProxyFile{Unit: recorded.Unit, File: file, check: checkOf(recorded.Unit), server: server}, nil
}

func (p *ProxyFile) Kind() string {
	return KindProxyFile
}

func (p *ProxyFile) ID() string {
	return p.File.Path
}

func (p *ProxyFile) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(p)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode proxy file: %s", p.File.Path)
	}

	return attrs, nil
}

func (p *ProxyFile) Diff(ctx context.Context) (Change, error) {
	return p.File.Diff(ctx)
}

// Apply writes the file and has the proxy take it. A file the proxy refuses
// is put back as it was before the error is returned.
func (p *ProxyFile) Apply(ctx context.Context) error {
	change, err := p.File.Diff(ctx)
	if err != nil {
		return err
	}

	if change.Action == ActionNone {
		if !p.reread {
			return nil
		}

		return settle(ctx, p.server, p.check, p.Unit, p.File.Path)
	}

	before, err := p.File.Snapshot(ctx)
	if err != nil {
		return err
	}

	if err := p.File.Apply(ctx); err != nil {
		return err
	}

	if err := settle(ctx, p.server, p.check, p.Unit, p.File.Path); err != nil {
		// The proxy runs on with the config it had, and the file goes back
		// to what that config read.
		if undo := p.File.Restore(ctx, before); undo != nil {
			return errors.Join(err, undo)
		}

		return err
	}

	return nil
}

// Stays is always false: the file is brrito's, written whole on every apply.
func (p *ProxyFile) Stays(_ bool) bool {
	return false
}

// Delete removes the file and has the proxy drop what it said.
//
// A config the proxy refuses without the file was broken before, by a file
// that is not brrito's: taking one of brrito's away breaks nothing. The file
// goes all the same, or the instance could never be removed, and the proxy
// serves what it has in memory until its config loads again.
func (p *ProxyFile) Delete(ctx context.Context, purge bool) error {
	if err := p.File.Delete(ctx, purge); err != nil {
		return err
	}

	if err := settle(ctx, p.server, p.check, p.Unit, "no "+p.File.Path); err != nil && !isRefused(err) {
		return err
	}

	return nil
}

func (p *ProxyFile) Snapshot(ctx context.Context) (jsontext.Value, error) {
	return p.File.Snapshot(ctx)
}

// Restore puts the file back as Snapshot found it, and has the proxy take
// that. A file that is as it was has nothing for the proxy to read again:
// Apply took back the one the proxy refused.
func (p *ProxyFile) Restore(ctx context.Context, snapshot jsontext.Value) error {
	if now, err := p.File.Snapshot(ctx); err == nil && bytes.Equal(now, snapshot) {
		return nil
	}

	if err := p.File.Restore(ctx, snapshot); err != nil {
		return err
	}

	return settle(ctx, p.server, p.check, p.Unit, "the "+p.File.Path+" from before")
}

// DisabledSite is a site the package of nginx turns on that brrito turns off:
// the link in sites-enabled. The package's default site claims every request
// no other server takes, as brrito's own server does, and nginx takes one such
// server.
//
// brrito moves the link out of sites-enabled and keeps it, and a remove moves
// it back. The link itself is the record of where it pointed, so a brrito that
// is killed halfway loses nothing.
type DisabledSite struct {
	Path string `json:"-"`
	// Unit is the unit nginx runs as.
	Unit string `json:"unit"`
	// Parked is where brrito keeps the link while the site is off.
	Parked string `json:"parked"`

	// check has nginx read its whole config, as ProxyFile's does.
	check ProxyCheck
	// applied says an apply turned the site off before, as state records.
	applied bool

	files  proxyFiles
	server proxyServer
}

// NewDisabledSite turns off the site whose link is path, and keeps the link
// at parked, for an instance that has not done so before. One that has is
// loaded from state.
func NewDisabledSite(files proxyFiles, server proxyServer, check ProxyCheck, unit, path, parked string) *DisabledSite {
	return &DisabledSite{Path: path, Unit: unit, Parked: parked, check: check, files: files, server: server}
}

// LoadDisabledSite builds a disabled site from what state keeps of it, with
// the check of the proxy that runs as its unit.
func LoadDisabledSite(files proxyFiles, server proxyServer, checkOf func(unit string) ProxyCheck, id string, attrs jsontext.Value) (*DisabledSite, error) {
	d := &DisabledSite{Path: id, applied: true, files: files, server: server}

	if err := json.Unmarshal(attrs, d); err != nil {
		return nil, errors.Wrap(err, "could not read disabled site from state: %s", id)
	}

	if d.Parked == "" {
		return nil, errors.New("could not read disabled site from state: %s: no place to keep its link", id)
	}

	d.check = checkOf(d.Unit)

	return d, nil
}

func (d *DisabledSite) Kind() string {
	return KindDisabledSite
}

func (d *DisabledSite) ID() string {
	return d.Path
}

func (d *DisabledSite) Attrs() (jsontext.Value, error) {
	attrs, err := json.Marshal(d)
	if err != nil {
		return nil, errors.Wrap(err, "could not encode disabled site: %s", d.Path)
	}

	return attrs, nil
}

// on reports whether the site's link is in sites-enabled. A file in its
// place is the admin's own site, which brrito does not move.
func (d *DisabledSite) on() (bool, error) {
	info, err := d.files.Lstat(d.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}

		return false, errors.Wrap(err, "could not check site: %s", d.Path)
	}

	if !info.IsSymlink() {
		return false, errors.New("could not turn off site %s: it is no link, as the package makes it, so it is yours. Move it out of the way, since brrito's server takes its place", d.Path)
	}

	return true, nil
}

// exists reports whether there is anything at name, a dangling link too.
func (d *DisabledSite) exists(name string) (bool, error) {
	if _, err := d.files.Lstat(name); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}

		return false, errors.Wrap(err, "could not check site: %s", name)
	}

	return true, nil
}

// Diff asks for the site to be turned off while its link is there. The
// first apply asks for it either way: the package that makes the link may
// be a step of the same apply, and so not on the machine when it is planned.
func (d *DisabledSite) Diff(_ context.Context) (Change, error) {
	on, err := d.on()
	if err != nil {
		return Change{}, err
	}

	switch {
	case on && d.applied:
		return update([]Difference{{Field: "enabled", Have: "true", Want: "false"}}), nil
	case !d.applied:
		return Change{Action: ActionCreate}, nil
	default:
		return Change{Action: ActionNone}, nil
	}
}

// Apply moves the link out of sites-enabled and has nginx drop the site. A
// config nginx refuses without the site gets the link back.
func (d *DisabledSite) Apply(ctx context.Context) error {
	on, err := d.on()
	if err != nil {
		return err
	}

	d.applied = true

	if !on {
		return nil
	}

	if err := d.park(ctx); err != nil {
		if undo := d.files.Rename(d.Parked, d.Path); undo != nil {
			return errors.Join(err, errors.Wrap(undo, "could not turn site back on: %s", d.Path))
		}

		return err
	}

	return nil
}

// park moves the link to where brrito keeps it, over one it kept before, and
// has nginx drop the site.
func (d *DisabledSite) park(ctx context.Context) error {
	if err := d.files.Rename(d.Path, d.Parked); err != nil {
		return errors.Wrap(err, "could not turn off site: %s", d.Path)
	}

	return settle(ctx, d.server, d.check, d.Unit, "no "+d.Path)
}

// Stays is always false: the link is no data of anyone's.
func (d *DisabledSite) Stays(_ bool) bool {
	return false
}

// Delete puts back the link brrito moved away, so that nginx serves what it
// did before brrito. A site that was off before brrito stays off, and so does
// one whose place something else has taken since.
//
// nginx may refuse its config with the site back on, as when the site's own
// file was deleted while it was off. The site then stays off, and its link
// goes: a remove leaves a config that loads. A config nginx refused before
// the link came back is broken by something else, and the link stays.
func (d *DisabledSite) Delete(ctx context.Context, _ bool) error {
	parked, err := d.exists(d.Parked)
	if err != nil || !parked {
		return err
	}

	taken, err := d.exists(d.Path)
	if err != nil {
		return err
	}

	room, err := d.exists(filepath.Dir(d.Path))
	if err != nil {
		return err
	}

	// With its place taken, or sites-enabled gone with the rest of nginx,
	// there is nowhere to put the link, and nothing brrito kept it for.
	if taken || !room {
		return d.drop(d.Parked)
	}

	broken := isRefused(d.test(ctx))

	err = d.unpark(ctx)

	switch {
	case err == nil, !isRefused(err):
		return err
	case broken:
		return nil
	default:
		return d.drop(d.Path)
	}
}

// test has nginx read its config as it is, when there is an nginx.
func (d *DisabledSite) test(ctx context.Context) error {
	state, err := d.server.UnitState(ctx, d.Unit)
	if err != nil || !state.Exists {
		return nil //nolint:nilerr // settle reports a unit that cannot be checked.
	}

	return checkConfig(ctx, d.server, d.check, d.Path)
}

// unpark moves the link back into sites-enabled and has nginx take the site.
func (d *DisabledSite) unpark(ctx context.Context) error {
	if err := d.files.Rename(d.Parked, d.Path); err != nil {
		return errors.Wrap(err, "could not turn site back on: %s", d.Path)
	}

	return settle(ctx, d.server, d.check, d.Unit, d.Path)
}

// drop removes a link brrito has no more use for.
func (d *DisabledSite) drop(name string) error {
	if err := d.files.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrap(err, "could not remove link of site: %s", name)
	}

	return nil
}

type disabledSiteSnapshot struct {
	// On says the site's link was in sites-enabled.
	On bool `json:"on"`
}

func (d *DisabledSite) Snapshot(_ context.Context) (jsontext.Value, error) {
	on, err := d.on()
	if err != nil {
		return nil, err
	}

	data, err := json.Marshal(disabledSiteSnapshot{On: on})
	if err != nil {
		return nil, errors.Wrap(err, "could not encode snapshot of site: %s", d.Path)
	}

	return data, nil
}

// Restore puts the link where Snapshot found it: back into sites-enabled
// after an Apply, and out of it again after a Delete. A link someone else
// put there since, or took away, is left as it is.
func (d *DisabledSite) Restore(ctx context.Context, data jsontext.Value) error {
	var snapshot disabledSiteSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return errors.Wrap(err, "could not read snapshot of site: %s", d.Path)
	}

	on, err := d.exists(d.Path)
	if err != nil || on == snapshot.On {
		return err
	}

	if !snapshot.On {
		if isLink, err := d.on(); err != nil || !isLink {
			return err
		}

		return d.park(ctx)
	}

	parked, err := d.exists(d.Parked)
	if err != nil || !parked {
		return err
	}

	return d.unpark(ctx)
}
