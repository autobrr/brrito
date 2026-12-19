package store

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/autobrr/brrito/internal/host"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// flaky is a server that fails its first requests in one way and then
// answers with the body.
type flaky struct {
	t    *testing.T
	body []byte
	// fails is how many requests fail before one gets the body.
	fails int32
	fail  func(w http.ResponseWriter)

	requests atomic.Int32
}

func (f *flaky) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	if f.requests.Add(1) <= f.fails {
		f.fail(w)

		return
	}

	_, _ = w.Write(f.body)
}

// reset drops the connection with a TCP reset, which the client reads as
// connection reset by peer, as it did from GitHub in #91's CI.
func reset(t *testing.T, w http.ResponseWriter) {
	t.Helper()

	conn, _, err := w.(http.Hijacker).Hijack()
	if !assert.NoError(t, err) {
		return
	}

	// A zero linger makes Close send RST in place of FIN.
	assert.NoError(t, conn.(*net.TCPConn).SetLinger(0))
	assert.NoError(t, conn.Close())
}

func status(code int, header ...string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}

		w.WriteHeader(code)
	}
}

// retryStore is a store whose waits between attempts are recorded and take
// no time, and whose retries are kept.
func retryStore(t *testing.T, f *host.Fake, client httpClient) (*Store, *[]time.Duration, *[]Retry) {
	t.Helper()

	s := NewStore(f, client, testDir, testCache)

	var waits []time.Duration

	s.wait = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)

		return ctx.Err()
	}

	var retries []Retry

	s.OnRetry(func(r Retry) { retries = append(retries, r) })

	return s, &waits, &retries
}

func TestStore_Add_Retry(t *testing.T) {
	data := release(t)

	tests := []struct {
		name      string
		fails     int32
		fail      func(t *testing.T) func(w http.ResponseWriter)
		wantWaits []time.Duration
		wantErr   string
	}{
		{
			name:  "reset",
			fails: 2,
			fail: func(t *testing.T) func(w http.ResponseWriter) {
				return func(w http.ResponseWriter) { reset(t, w) }
			},
			wantWaits: []time.Duration{time.Second, 2 * time.Second},
			wantErr:   "connection reset by peer",
		},
		{
			// The answer began and the connection went in the middle of it.
			name:  "reset_in_body",
			fails: 1,
			fail: func(t *testing.T) func(w http.ResponseWriter) {
				return func(w http.ResponseWriter) {
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
					_, _ = w.Write(data[:len(data)/2])
					w.(http.Flusher).Flush()
					reset(t, w)
				}
			},
			wantWaits: []time.Duration{time.Second},
		},
		{
			name:      "server_error",
			fails:     3,
			fail:      func(*testing.T) func(w http.ResponseWriter) { return status(http.StatusBadGateway) },
			wantWaits: []time.Duration{time.Second, 2 * time.Second, 4 * time.Second},
			wantErr:   "the server answered 502 Bad Gateway",
		},
		{
			name:  "too_many_requests",
			fails: 1,
			fail: func(*testing.T) func(w http.ResponseWriter) {
				return status(http.StatusTooManyRequests, "Retry-After", "7")
			},
			// The server's wait, which is longer than brrito's own.
			wantWaits: []time.Duration{7 * time.Second},
			wantErr:   "the server answered 429 Too Many Requests",
		},
		{
			name:  "retry_after_capped",
			fails: 1,
			fail: func(*testing.T) func(w http.ResponseWriter) {
				return status(http.StatusServiceUnavailable, "Retry-After", "3600")
			},
			wantWaits: []time.Duration{maxRetryDelay},
		},
		{
			// A date, or anything that is no number of seconds, leaves
			// brrito's own wait.
			name:  "retry_after_date",
			fails: 1,
			fail: func(*testing.T) func(w http.ResponseWriter) {
				return status(http.StatusServiceUnavailable, "Retry-After", "Fri, 31 Dec 2027 23:59:59 GMT")
			},
			wantWaits: []time.Duration{time.Second},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := &flaky{t: t, body: data, fails: tt.fails, fail: tt.fail(t)}
			ts := httptest.NewServer(server)
			defer ts.Close()

			f := host.NewFake()
			s, waits, retries := retryStore(t, f, ts.Client())

			a := artifact(data)
			a.URL = ts.URL + "/autobrr.tar.gz"

			dir, err := s.Add(t.Context(), a)
			require.NoError(t, err)
			assert.Equal(t, s.Dir(a), dir)

			assert.Equal(t, tt.fails+1, server.requests.Load())
			assert.Equal(t, tt.wantWaits, *waits)

			require.Len(t, *retries, int(tt.fails))

			for i, r := range *retries {
				assert.Equal(t, a.URL, r.URL)
				assert.Equal(t, i+1, r.Attempt)
				assert.Equal(t, tt.wantWaits[i], r.Delay)
				require.ErrorContains(t, r.Err, "could not download: "+a.URL)
				require.ErrorContains(t, r.Err, tt.wantErr)
			}

			assert.Empty(t, names(t, f, testDownloads))
		})
	}
}

// What a retry cannot change is reported at once: a missing file, a request
// the server refuses, and bytes that are not what the lock pins.
func TestStore_Add_NoRetry(t *testing.T) {
	data := release(t)

	tests := []struct {
		name    string
		handler http.HandlerFunc
		wantErr string
		wantIs  error
	}{
		{
			name:    "not_found",
			handler: func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) },
			wantErr: "the server answered 404 Not Found",
		},
		{
			name:    "forbidden",
			handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
			wantErr: "the server answered 403 Forbidden",
		},
		{
			name:    "checksum_mismatch",
			handler: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("other bytes")) },
			wantIs:  ErrChecksum,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				tt.handler(w, r)
			}))
			defer ts.Close()

			s, waits, retries := retryStore(t, host.NewFake(), ts.Client())

			a := artifact(data)
			a.URL = ts.URL + "/autobrr.tar.gz"

			_, err := s.Add(t.Context(), a)
			require.Error(t, err)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			}

			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}

			assert.Equal(t, int32(1), requests.Load())
			assert.Empty(t, *waits)
			assert.Empty(t, *retries)
		})
	}
}

// A server that keeps failing gets a bounded number of tries, and the error
// says how many and keeps the last cause.
func TestStore_Add_RetryGivesUp(t *testing.T) {
	data := release(t)

	server := &flaky{body: data, fails: 100}
	server.t = t
	server.fail = func(w http.ResponseWriter) { reset(t, w) }

	ts := httptest.NewServer(server)
	defer ts.Close()

	s, waits, retries := retryStore(t, host.NewFake(), ts.Client())

	a := artifact(data)
	a.URL = ts.URL + "/autobrr.tar.gz"

	_, err := s.Add(t.Context(), a)
	require.ErrorContains(t, err, "could not download: "+a.URL)
	require.ErrorContains(t, err, "gave up after 5 attempts")
	require.ErrorIs(t, err, syscall.ECONNRESET)

	assert.Equal(t, int32(downloadAttempts), server.requests.Load())
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}, *waits)
	assert.Len(t, *retries, downloadAttempts-1)
}

// A run stopped during the wait between two attempts stops there, without
// another request.
func TestStore_Add_RetryCanceled(t *testing.T) {
	data := release(t)

	unavailable := status(http.StatusServiceUnavailable)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { unavailable(w) }))
	defer ts.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	s := NewStore(host.NewFake(), ts.Client(), testDir, testCache)

	var retries int

	s.OnRetry(func(Retry) {
		retries++

		cancel()
	})

	a := artifact(data)
	a.URL = ts.URL + "/autobrr.tar.gz"

	start := time.Now()

	_, err := s.Add(ctx, a)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "could not download: "+a.URL)
	assert.Equal(t, 1, retries)
	// The real wait is a second, and the cancel ends it.
	assert.Less(t, time.Since(start), time.Second)
}

// A source of a build comes through the same download and gets the same
// retries.
func TestStore_Unpack_Retry(t *testing.T) {
	data := []byte("source file\n")

	server := &flaky{body: data, fails: 1}
	server.t = t
	server.fail = func(w http.ResponseWriter) { reset(t, w) }

	ts := httptest.NewServer(server)
	defer ts.Close()

	f := host.NewFake()
	s, waits, _ := retryStore(t, f, ts.Client())

	src := Source{URL: ts.URL + "/source.txt", SHA256: sum(data), File: "source.txt"}
	require.NoError(t, f.MkdirAll("/work", 0o755))
	require.NoError(t, s.Unpack(t.Context(), src, "/work/source"))

	assert.Equal(t, int32(2), server.requests.Load())
	assert.Equal(t, []time.Duration{time.Second}, *waits)
}

// Over HTTP/2 a body that breaks off is a reset stream, which net/http
// reports with an error type of its own and no errno. It is retried as a
// reset connection is.
func TestStore_Add_Retry_HTTP2StreamReset(t *testing.T) {
	data := release(t)

	var requests atomic.Int32

	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data[:len(data)/2])
			w.(http.Flusher).Flush()

			// Ends the stream with RST_STREAM.
			panic(http.ErrAbortHandler)
		}

		assert.Equal(t, 2, r.ProtoMajor)
		_, _ = w.Write(data)
	}))
	ts.EnableHTTP2 = true
	ts.StartTLS()

	defer ts.Close()

	s, waits, retries := retryStore(t, host.NewFake(), ts.Client())

	a := artifact(data)
	a.URL = ts.URL + "/autobrr.tar.gz"

	_, err := s.Add(t.Context(), a)
	require.NoError(t, err)

	assert.Equal(t, int32(2), requests.Load())
	assert.Equal(t, []time.Duration{time.Second}, *waits)
	require.Len(t, *retries, 1)
	assert.ErrorContains(t, (*retries)[0].Err, "stream error")
}

// A TLS handshake the server refuses, and a host that does not exist, are
// the same on the next try.
func TestStore_Add_NoRetry_Permanent(t *testing.T) {
	data := release(t)

	t.Run("tls_alert", func(t *testing.T) {
		ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(data)
		}))
		ts.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
		// The server logs each refused handshake.
		ts.Config.ErrorLog = log.New(io.Discard, "", 0)
		ts.StartTLS()

		defer ts.Close()

		client := ts.Client()
		// The mismatch is the test: the server refuses the handshake.
		client.Transport.(*http.Transport).TLSClientConfig.MaxVersion = tls.VersionTLS12 //nolint:gosec // G402: the old version is what the server must refuse.

		s, waits, _ := retryStore(t, host.NewFake(), client)

		a := artifact(data)
		a.URL = ts.URL + "/autobrr.tar.gz"

		_, err := s.Add(t.Context(), a)
		require.ErrorContains(t, err, "protocol version not supported")
		assert.NotContains(t, err.Error(), "gave up")
		assert.Empty(t, *waits)
	})

	t.Run("no_such_host", func(t *testing.T) {
		client := &fakeHTTP{err: &net.DNSError{Err: "no such host", Name: "example.invalid", IsNotFound: true}}
		s, waits, _ := retryStore(t, host.NewFake(), client)

		_, err := s.Add(t.Context(), artifact(data))
		require.ErrorContains(t, err, "no such host")
		assert.Len(t, client.requests, 1)
		assert.Empty(t, *waits)
	})

	// A lookup that failed for another reason, such as a resolver that did
	// not answer in time, may pass.
	t.Run("lookup_timeout", func(t *testing.T) {
		client := &fakeHTTP{err: &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true}}
		s, waits, _ := retryStore(t, host.NewFake(), client)

		_, err := s.Add(t.Context(), artifact(data))
		require.ErrorContains(t, err, "gave up after 5 attempts")
		assert.Len(t, client.requests, downloadAttempts)
		assert.Len(t, *waits, downloadAttempts-1)
	})
}

func TestRetryAfter(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"":                              0,
		"0":                             0,
		"-3":                            0,
		"1.5":                           0,
		"Fri, 31 Dec 2027 23:59:59 GMT": 0,
		" 5 ":                           5 * time.Second,
		"60":                            time.Minute,
		"61":                            maxRetryDelay,
		"99999999999999999999":          maxRetryDelay,
	} {
		assert.Equal(t, want, retryAfter(value), value)
	}
}
