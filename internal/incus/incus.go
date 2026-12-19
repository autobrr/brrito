// Package incus gives tests throwaway machines by driving the incus CLI.
package incus

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/brrito/pkg/errors"
)

const pollInterval = time.Second

// Result is what one command left behind.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// runFunc runs the incus CLI. A command that ran and exited non-zero comes back
// as a Result with that ExitCode and a nil error.
type runFunc func(ctx context.Context, args ...string) (Result, error)

type Client struct {
	run runFunc
}

func NewClient() *Client {
	return &Client{
		run: run,
	}
}

type LaunchOptions struct {
	// Image names a remote image, such as images:debian/13.
	Image string
	Name  string
	// VM launches a virtual machine in place of a system container.
	VM bool
	// Nesting lets a system container run containers of its own, which it
	// may not by default. A virtual machine has its own kernel and needs no
	// leave.
	Nesting bool
	// CPUs and Memory size a virtual machine, which Incus gives one CPU and
	// 1GiB unless told otherwise. Memory is a size as Incus reads it, such
	// as 8GiB. A system container has the whole of its host and takes
	// neither.
	CPUs   int
	Memory string
}

// Launch creates and starts an instance. It returns once the instance has
// started, which is before it has booted: call WaitReady before using it.
func (c *Client) Launch(ctx context.Context, opts LaunchOptions) (*Instance, error) {
	args := []string{"launch", opts.Image, opts.Name}
	switch {
	case opts.VM:
		args = append(args, "--vm")

		if opts.CPUs > 0 {
			args = append(args, "--config", "limits.cpu="+strconv.Itoa(opts.CPUs))
		}

		if opts.Memory != "" {
			args = append(args, "--config", "limits.memory="+opts.Memory)
		}
	case opts.Nesting:
		args = append(args, "--config", "security.nesting=true")
	}

	if err := c.incus(ctx, args...); err != nil {
		return nil, errors.Wrap(err, "could not launch instance: %s image: %s", opts.Name, opts.Image)
	}

	return &Instance{Name: opts.Name, client: c}, nil
}

// incus runs a subcommand that has to succeed.
func (c *Client) incus(ctx context.Context, args ...string) error {
	res, err := c.run(ctx, args...)
	if err != nil {
		return err
	}

	if res.ExitCode != 0 {
		return errors.New("incus %s exited %d: %s", args[0], res.ExitCode, strings.TrimSpace(res.Stderr))
	}

	return nil
}

type Instance struct {
	Name string

	client *Client
}

// Instance returns the instance of that name, whether or not it exists:
// for one a launch that was stopped may have made after all.
func (c *Client) Instance(name string) *Instance {
	return &Instance{Name: name, client: c}
}

// WaitReady blocks until the instance has booted or ctx ends.
//
// A system container usually settles on degraded, because some units cannot
// start without a kernel of their own, so degraded counts as booted. Any other
// answer is retried: a VM refuses exec until its agent is up, and systemctl
// reports offline until the bus is.
func (i *Instance) WaitReady(ctx context.Context) error {
	var state string

	for {
		res, err := i.client.run(ctx, "exec", i.Name, "--", "systemctl", "is-system-running", "--wait")
		if ctx.Err() != nil {
			return errors.Wrap(ctx.Err(), "instance %s did not boot, last state: '%s'", i.Name, state)
		}

		if err != nil {
			return errors.Wrap(err, "could not read boot state of instance: %s", i.Name)
		}

		state = strings.TrimSpace(res.Stdout)
		if state == "running" || state == "degraded" {
			return nil
		}

		select {
		case <-ctx.Done():
			return errors.Wrap(ctx.Err(), "instance %s did not boot, last state: '%s'", i.Name, state)
		case <-time.After(pollInterval):
		}
	}
}

// Exec runs a command inside the instance. A non-zero exit returns the Result
// together with an error, so a test can still assert on the code and the output.
func (i *Instance) Exec(ctx context.Context, command ...string) (Result, error) {
	if len(command) == 0 {
		return Result{}, errors.New("could not exec in instance %s: no command given", i.Name)
	}

	args := append([]string{"exec", i.Name, "--"}, command...)

	res, err := i.client.run(ctx, args...)
	if err != nil {
		return res, errors.Wrap(err, "could not exec in instance: %s", i.Name)
	}

	if res.ExitCode != 0 {
		return res, errors.New("command '%s' exited %d in instance %s: %s", strings.Join(command, " "), res.ExitCode, i.Name, strings.TrimSpace(res.Stderr))
	}

	return res, nil
}

// PushFile copies a host file to an absolute path in the instance, owned by
// root. Missing parent directories are created.
func (i *Instance) PushFile(ctx context.Context, src, dst string, mode fs.FileMode) error {
	if !path.IsAbs(dst) {
		return errors.New("could not push file to instance %s: destination is not absolute: %s", i.Name, dst)
	}

	args := []string{
		"file", "push",
		"--create-dirs",
		"--uid=0",
		"--gid=0",
		fmt.Sprintf("--mode=%04o", mode.Perm()),
		src,
		i.Name + dst,
	}

	if err := i.client.incus(ctx, args...); err != nil {
		return errors.Wrap(err, "could not push file to instance: %s file: %s", i.Name, dst)
	}

	return nil
}

// Delete stops the instance and removes it.
func (i *Instance) Delete(ctx context.Context) error {
	if err := i.client.incus(ctx, "delete", "--force", i.Name); err != nil {
		return errors.Wrap(err, "could not delete instance: %s", i.Name)
	}

	return nil
}

func run(ctx context.Context, args ...string) (Result, error) {
	var stdout, stderr bytes.Buffer

	cmd := exec.CommandContext(ctx, "incus", args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()

	res := Result{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}

	if err == nil {
		return res, nil
	}

	// A command killed by ctx reports the ctx error, not an exit code, so it
	// falls through to the wrap below.
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		res.ExitCode = exitErr.ExitCode()

		return res, nil
	}

	return res, errors.Wrap(err, "could not run incus %s", args[0])
}
