package launchdarkly

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewLDClientConfigPreservesExplicitScheme(t *testing.T) {
	t.Parallel()

	cfg := newLDClientConfig("http://127.0.0.1:8080", DEFAULT_HTTP_TIMEOUT_S, APIVersion, standardRetryPolicy)
	assert.Equal(t, "127.0.0.1:8080", cfg.Host)
	assert.Equal(t, "http", cfg.Scheme)
}

func TestNewLDClientConfigWithoutSchemeUsesDefaultScheme(t *testing.T) {
	t.Parallel()

	cfg := newLDClientConfig("127.0.0.1:8080", DEFAULT_HTTP_TIMEOUT_S, APIVersion, standardRetryPolicy)
	assert.Equal(t, "127.0.0.1:8080", cfg.Host)
	assert.Equal(t, "https", cfg.Scheme)
}

func TestAPIHostForms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		apiHost       string
		wantScheme    string
		wantHost      string
		wantCanonical string
		wantBaseURL   string
	}{
		{"app.launchdarkly.com", "https", "app.launchdarkly.com", "app.launchdarkly.com", "https://app.launchdarkly.com"},
		{"localhost:8090", "https", "localhost:8090", "localhost:8090", "https://localhost:8090"},
		{"127.0.0.1:8080", "https", "127.0.0.1:8080", "127.0.0.1:8080", "https://127.0.0.1:8080"},
		{"https://app.launchdarkly.com", "https", "app.launchdarkly.com", "app.launchdarkly.com", "https://app.launchdarkly.com"},
		{"https://ld.example.com:8443", "https", "ld.example.com:8443", "ld.example.com:8443", "https://ld.example.com:8443"},
		{"http://localhost:8090", "http", "localhost:8090", "http://localhost:8090", "http://localhost:8090"},
		{"HTTP://localhost:8090", "http", "localhost:8090", "http://localhost:8090", "http://localhost:8090"},
		{"http://localhost:8090/", "http", "localhost:8090", "http://localhost:8090", "http://localhost:8090"},
		{"https://app.launchdarkly.com/", "https", "app.launchdarkly.com", "app.launchdarkly.com", "https://app.launchdarkly.com"},
		{"localhost:8090/", "https", "localhost:8090", "localhost:8090", "https://localhost:8090"},
		{"http://localhost:8090/api/v2", "http", "localhost:8090", "http://localhost:8090", "http://localhost:8090"},
		{"", "https", "app.launchdarkly.com", "app.launchdarkly.com", "https://app.launchdarkly.com"},
		{"  ", "https", "app.launchdarkly.com", "app.launchdarkly.com", "https://app.launchdarkly.com"},
	}
	for _, tt := range tests {
		t.Run(tt.apiHost, func(t *testing.T) {
			t.Parallel()
			scheme, host := parseAPIHost(tt.apiHost)
			assert.Equal(t, tt.wantScheme, scheme)
			assert.Equal(t, tt.wantHost, host)
			assert.Equal(t, tt.wantCanonical, canonicalAPIHost(tt.apiHost))
			assert.Equal(t, tt.wantBaseURL, apiBaseURL(tt.apiHost))
			assert.Equal(t, tt.wantBaseURL+"/api/v2/projects/proj", buildProjectURL(tt.apiHost, "proj"))
			// The canonical form the Client stores must parse back to the same
			// scheme and host.
			cScheme, cHost := parseAPIHost(canonicalAPIHost(tt.apiHost))
			assert.Equal(t, tt.wantScheme, cScheme)
			assert.Equal(t, tt.wantHost, cHost)

			cfg := newLDClientConfig(tt.apiHost, DEFAULT_HTTP_TIMEOUT_S, APIVersion, standardRetryPolicy)
			assert.Equal(t, tt.wantScheme, cfg.Scheme)
			assert.Equal(t, tt.wantHost, cfg.Host)
		})
	}
}

// TestPlainHTTPAPIHost makes real plain-HTTP calls to a local server through
// both the generated API client and a raw HTTP helper, as a provider pointed
// at a local LaunchDarkly (api_host = "http://localhost:8090") would.
func TestPlainHTTPAPIHost(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		assert.Equal(t, "test-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v2/projects/proj" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"_id":"p1","key":"proj","name":"Project","tags":[],"includeInSnippetByDefault":false,"_links":{},"requireViewAssociationForNewFlags":true,"requireViewAssociationForNewSegments":false}`))
	}))
	t.Cleanup(ts.Close)
	require.True(t, strings.HasPrefix(ts.URL, "http://"))

	client, err := newClient("test-token", ts.URL, false, DEFAULT_HTTP_TIMEOUT_S, DEFAULT_MAX_CONCURRENCY)
	require.NoError(t, err)
	assert.Equal(t, ts.URL, client.apiHost)

	project, _, err := client.ld.ProjectsApi.GetProject(client.ctx, "proj").Execute()
	require.NoError(t, err)
	assert.Equal(t, "proj", project.Key)

	settings, err := getProjectViewSettings(context.Background(), client, "proj")
	require.NoError(t, err)
	assert.True(t, settings.RequireViewAssociationForNewFlags)
	assert.False(t, settings.RequireViewAssociationForNewSegments)

	beta, err := client.betaClientFromConfig()
	require.NoError(t, err)
	assert.Equal(t, ts.URL, beta.apiHost)
	assert.Equal(t, "http", beta.ld.GetConfig().Scheme)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"GET /api/v2/projects/proj", "GET /api/v2/projects/proj"}, paths)
}

func TestNewLDClientConfigSetsDefaultAPIVersionHeaderForStandardClient(t *testing.T) {
	t.Parallel()

	cfg := newLDClientConfig("127.0.0.1:8080", DEFAULT_HTTP_TIMEOUT_S, APIVersion, standardRetryPolicy)
	assert.Equal(t, APIVersion, cfg.DefaultHeader["LD-API-Version"])
}

func TestNewLDClientConfigSkipsDefaultAPIVersionHeaderForBetaClient(t *testing.T) {
	t.Parallel()

	cfg := newLDClientConfig("127.0.0.1:8080", DEFAULT_HTTP_TIMEOUT_S, "beta", standardRetryPolicy)
	_, ok := cfg.DefaultHeader["LD-API-Version"]
	assert.False(t, ok)
}

func TestHandleRateLimits(t *testing.T) {
	t.Run("no retries needed", func(t *testing.T) {
		t.Parallel()
		calls := 0

		// create a test server
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(http.StatusOK)
		}))
		defer ts.Close()

		// create a client
		client, err := newClient("token", ts.URL, false, DEFAULT_HTTP_TIMEOUT_S, DEFAULT_MAX_CONCURRENCY)
		require.NoError(t, err)

		res, err := client.ld.GetConfig().HTTPClient.Get(ts.URL)
		require.NoError(t, err)
		assert.Equal(t, res.StatusCode, http.StatusOK)
		assert.Equal(t, calls, 1)
	})

	t.Run("max retries exceeded", func(t *testing.T) {
		t.Parallel()
		calls := 0

		// create a test server
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Add("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(100*time.Millisecond).UnixNano()/int64(time.Millisecond), 10))
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer ts.Close()

		// create a client
		client, err := newClient("token", ts.URL, false, DEFAULT_HTTP_TIMEOUT_S, DEFAULT_MAX_CONCURRENCY)
		require.NoError(t, err)

		res, err := client.ld.GetConfig().HTTPClient.Get(ts.URL)
		require.NoError(t, err)
		assert.Equal(t, res.StatusCode, http.StatusTooManyRequests)
		assert.Equal(t, calls, MAX_RETRIES+1)
	})

	t.Run("retry resolved with header", func(t *testing.T) {
		t.Parallel()
		calls := 0

		// create a test server
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++

			if calls == 3 {
				w.WriteHeader(http.StatusOK)
				return
			}

			w.Header().Add("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(100*time.Millisecond).UnixNano()/int64(time.Millisecond), 10))
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer ts.Close()

		// create a client
		client, err := newClient("token", ts.URL, false, 20, DEFAULT_MAX_CONCURRENCY)
		require.NoError(t, err)

		res, err := client.ld.GetConfig().HTTPClient.Get(ts.URL)
		require.NoError(t, err)
		assert.Equal(t, res.StatusCode, http.StatusOK)
		assert.Equal(t, 3, calls)
	})

	t.Run("retry resolved with negative header", func(t *testing.T) {
		t.Parallel()
		calls := 0

		// create a test server
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++

			if calls == 3 {
				w.WriteHeader(http.StatusOK)
				return
			}

			w.Header().Add("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(-100*time.Millisecond).UnixNano()/int64(time.Millisecond), 10))
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer ts.Close()

		// create a client
		client, err := newClient("token", ts.URL, false, DEFAULT_HTTP_TIMEOUT_S, DEFAULT_MAX_CONCURRENCY)
		require.NoError(t, err)

		res, err := client.ld.GetConfig().HTTPClient.Get(ts.URL)
		require.NoError(t, err)
		assert.Equal(t, res.StatusCode, http.StatusOK)
		assert.Equal(t, 3, calls)
	})

	t.Run("retry resolved without header", func(t *testing.T) {
		t.Parallel()
		calls := 0

		// create a test server
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++

			if calls == 3 {
				w.WriteHeader(http.StatusOK)
				return
			}

			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer ts.Close()

		// create a client
		client, err := newClient("token", ts.URL, false, DEFAULT_HTTP_TIMEOUT_S, DEFAULT_MAX_CONCURRENCY)
		require.NoError(t, err)

		res, err := client.ld.GetConfig().HTTPClient.Get(ts.URL)
		require.NoError(t, err)
		assert.Equal(t, res.StatusCode, http.StatusOK)
		assert.Equal(t, 3, calls)
	})
}

func Test404RetryClient(t *testing.T) {
	t.Run("no retries needed", func(t *testing.T) {
		t.Parallel()
		calls := 0

		// create a test server
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(http.StatusOK)
		}))
		defer ts.Close()

		// create a client
		client, err := newClient("token", ts.URL, false, DEFAULT_HTTP_TIMEOUT_S, DEFAULT_MAX_CONCURRENCY)
		require.NoError(t, err)

		res, err := client.ld404Retry.GetConfig().HTTPClient.Get(ts.URL)
		require.NoError(t, err)
		assert.Equal(t, res.StatusCode, http.StatusOK)
		assert.Equal(t, calls, 1)
	})

	t.Run("max retries exceeded", func(t *testing.T) {
		t.Parallel()
		calls := 0

		// create a test server
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(http.StatusNotFound)
		}))
		defer ts.Close()

		// create a client
		client, err := newClient("token", ts.URL, false, DEFAULT_HTTP_TIMEOUT_S, DEFAULT_MAX_CONCURRENCY)
		require.NoError(t, err)

		res, err := client.ld404Retry.GetConfig().HTTPClient.Get(ts.URL)
		require.NoError(t, err)
		assert.Equal(t, res.StatusCode, http.StatusNotFound)
		assert.Equal(t, calls, MAX_RETRIES+1)
	})

	t.Run("Resource found after a few retries", func(t *testing.T) {
		t.Parallel()
		calls := 0

		// create a test server
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++

			if calls == 3 {
				w.WriteHeader(http.StatusOK)
				return
			}

			w.WriteHeader(http.StatusNotFound)
		}))
		defer ts.Close()

		// create a client
		client, err := newClient("token", ts.URL, false, DEFAULT_HTTP_TIMEOUT_S, DEFAULT_MAX_CONCURRENCY)
		require.NoError(t, err)

		res, err := client.ld404Retry.GetConfig().HTTPClient.Get(ts.URL)
		require.NoError(t, err)
		assert.Equal(t, res.StatusCode, http.StatusOK)
		assert.Equal(t, 3, calls)
	})
}

func TestSemaphoreConcurrencyLimits(t *testing.T) {
	t.Parallel()

	// Track concurrent requests
	var concurrentRequests int32
	var maxConcurrentRequests int32

	// Create a test server that tracks concurrency
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Increment concurrent requests
		current := atomic.AddInt32(&concurrentRequests, 1)
		defer atomic.AddInt32(&concurrentRequests, -1)

		// Track max concurrent requests
		for {
			max := atomic.LoadInt32(&maxConcurrentRequests)
			if current <= max || atomic.CompareAndSwapInt32(&maxConcurrentRequests, max, current) {
				break
			}
		}

		// Simulate some work
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	// Create client with max concurrency of 3
	maxConcurrency := 2
	client, err := newClient("token", ts.URL, false, DEFAULT_HTTP_TIMEOUT_S, maxConcurrency)
	require.NoError(t, err)

	// Launch 10 simultaneous requests
	numRequests := 10
	var wg sync.WaitGroup
	errors := make(chan error, numRequests)

	for i := 0; i < numRequests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := client.withConcurrency(client.ctx, func() error {
				_, err := client.ld.GetConfig().HTTPClient.Get(ts.URL)
				return err
			})
			if err != nil {
				errors <- err
			}
		}()
	}

	wg.Wait()
	close(errors)

	// Check that no errors occurred
	for err := range errors {
		require.NoError(t, err)
	}

	// Verify that max concurrent requests never exceeded the semaphore limit
	maxConcurrent := atomic.LoadInt32(&maxConcurrentRequests)
	assert.LessOrEqual(t, maxConcurrent, int32(maxConcurrency),
		"Max concurrent requests (%d) exceeded semaphore limit (%d)", maxConcurrent, maxConcurrency)
}
