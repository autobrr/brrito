package store

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/autobrr/brrito/pkg/errors"
)

const (
	// downloadAttempts is how often a download is tried in all. The pauses
	// between them double from firstRetryDelay: 1, 2, 4 and 8 seconds, so a
	// server that stays down costs 15 seconds of waiting.
	downloadAttempts = 5
	firstRetryDelay  = time.Second
	// maxRetryDelay caps a pause, the server's Retry-After included. The
	// apply lock is held while brrito waits.
	maxRetryDelay = time.Minute
)

// Retry is a download that failed in a way that may pass, and that brrito
// tries again after Delay. Attempt counts from 1 and is the one that failed.
type Retry struct {
	URL     string
	Attempt int
	Delay   time.Duration
	Err     error
}

// transient marks a failed attempt that another may get past. after is the
// pause the server asked for, zero when it asked for none.
type transient struct {
	err   error
	after time.Duration
}

func (t *transient) Error() string {
	return t.err.Error()
}

func (t *transient) Unwrap() error {
	return t.err
}

// bodyReader keeps the error the answer's body failed with, so that a
// failed save can tell the network's failure from the disk's.
type bodyReader struct {
	r   io.Reader
	err error
}

func (b *bodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}

	return n, err //nolint:wrapcheck // io.Copy reads io.EOF as the end, so it passes as it is.
}

// passing reports whether a request failed in a way the network may get
// past on the next try: a reset or refused connection, a timeout, a lookup
// that failed, or a connection that ended early.
func passing(err error) bool {
	if permanent(err) {
		return false
	}

	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE) {
		return true
	}

	_, ok := errors.AsType[net.Error](err)

	return ok
}

// permanent reports the failures of the network that are the same on the
// next try: a certificate the machine does not trust, a TLS handshake the
// server refused, and a host that does not exist.
func permanent(err error) bool {
	// crypto/tls reports an alert the server sent as a *net.OpError with
	// this Op, around a type of its own. tls.AlertError is QUIC's alone.
	if opErr, ok := errors.AsType[*net.OpError](err); ok && opErr.Op == "remote error" {
		return true
	}

	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok && dnsErr.IsNotFound {
		return true
	}

	_, verification := errors.AsType[*tls.CertificateVerificationError](err)
	_, authority := errors.AsType[x509.UnknownAuthorityError](err)
	_, hostname := errors.AsType[x509.HostnameError](err)
	_, invalid := errors.AsType[x509.CertificateInvalidError](err)
	_, roots := errors.AsType[x509.SystemRootsError](err)

	return verification || authority || hostname || invalid || roots
}

// retryDelay is the pause after the given failed attempt: double the one
// before, or what the server asked for when that is longer, and never more
// than maxRetryDelay.
func retryDelay(attempt int, after time.Duration) time.Duration {
	delay := firstRetryDelay << (attempt - 1)

	return min(max(delay, after), maxRetryDelay)
}

// retryAfter reads a Retry-After header given in seconds. A date is rare on
// a download, and brrito's own pause stands in for it. A number past the
// cap is the cap, however many digits it has.
func retryAfter(value string) time.Duration {
	seconds, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
	if errors.Is(err, strconv.ErrRange) || (err == nil && seconds > uint64(maxRetryDelay/time.Second)) {
		return maxRetryDelay
	}

	if err != nil {
		return 0
	}

	return time.Duration(seconds) * time.Second
}

// sleep waits for d, or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // The caller names the download.
	case <-timer.C:
		return nil
	}
}
