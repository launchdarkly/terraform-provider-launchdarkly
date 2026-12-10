package launchdarkly

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/semaphore"

	retryablehttp "github.com/hashicorp/go-retryablehttp"
	ldapi "github.com/launchdarkly/api-client-go/v25"
)

//nolint:staticcheck // The version string gets updated at build time using -ldflags
var version = "unreleased"

const (
	APIVersion              = "20240415"
	MAX_RETRIES             = 12
	RETRY_WAIT_MIN          = 200 * time.Millisecond
	RETRY_WAIT_MAX          = 10000 * time.Millisecond
	DEFAULT_MAX_CONCURRENCY = 1 // provider-specific parallelism to avoid hitting rate limits / timeouts
)

// Client is used by the provider to access the ld API.
type Client struct {
	apiKey  string
	apiHost string

	// ld is the standard API client that we use in most cases to interact with LaunchDarkly's APIs.
	ld *ldapi.APIClient

	// ld404Retry is the same as ld except that it will also retry 404s with an exponential backoff. In most cases `ld` should be used instead. sc-218015
	ld404Retry     *ldapi.APIClient
	ctx            context.Context
	fallbackClient *http.Client

	semaphore *semaphore.Weighted

	// httpTimeout and maxConcurrency retain the values this client was
	// constructed with so that derived clients (see betaClientFromConfig)
	// inherit the operator's provider configuration instead of silently
	// falling back to the package defaults.
	httpTimeout    int
	maxConcurrency int

	// archiveFlagsOnDestroy: when true, launchdarkly_feature_flag Delete
	// archives the flag instead of deleting it. Configured at the provider
	// level via the archive_flags_on_destroy attribute. Defaults to false.
	archiveFlagsOnDestroy bool
}

// betaClientFromConfig returns a beta-API client that inherits this client's
// credentials *and* its configured http_timeout / max_concurrency. Call sites
// must prefer this over calling newBetaClient with the DEFAULT_* constants,
// which pins every beta endpoint to a 20s timeout and a concurrency of 1
// regardless of what the operator configured on the provider block.
//
// The returned client carries its own semaphore rather than sharing this
// client's. Sharing would bound total in-flight requests more tightly, but a
// beta call issued from inside a withConcurrency closure would then deadlock
// against a semaphore the same goroutine already holds. Separate semaphores
// means a fully saturated provider can have up to 2x max_concurrency requests
// in flight; the 429 backoff in standardRetryPolicy absorbs that.
func (c *Client) betaClientFromConfig() (*Client, error) {
	timeout := c.httpTimeout
	if timeout <= 0 {
		timeout = DEFAULT_HTTP_TIMEOUT_S
	}
	concurrency := c.maxConcurrency
	if concurrency <= 0 {
		concurrency = DEFAULT_MAX_CONCURRENCY
	}
	return newBetaClient(c.apiKey, c.apiHost, false, timeout, concurrency)
}

func (c *Client) withConcurrency(ctx context.Context, fn func() error) error {
	// this will block if the semaphore has reached its maxConcurrent requests
	if err := c.semaphore.Acquire(ctx, 1); err != nil {
		return fmt.Errorf("failed to acquire semaphore: %w", err)
	}
	defer c.semaphore.Release(1)

	return fn()
}

// we pass maxConcurrent through here so that we can set it differently for tests
func newClient(token string, apiHost string, oauth bool, httpTimeoutSeconds, maxConcurrent int) (*Client, error) {
	return baseNewClient(token, apiHost, oauth, httpTimeoutSeconds, APIVersion, maxConcurrent)
}

func newBetaClient(token string, apiHost string, oauth bool, httpTimeoutSeconds, maxConcurrent int) (*Client, error) {
	return baseNewClient(token, apiHost, oauth, httpTimeoutSeconds, "beta", maxConcurrent)
}

// parseAPIHost splits an api_host value into the scheme and host[:port] to
// send requests to. An explicit http:// or https:// scheme is honoured, so a
// local LaunchDarkly at http://localhost:8090 is reached over plain HTTP.
// Anything without one, a bare host or host:port, uses https. Any path or
// trailing slash is dropped, and an empty value means the default
// LaunchDarkly host.
func parseAPIHost(apiHost string) (scheme, host string) {
	host = strings.TrimSpace(apiHost)
	if host == "" {
		host = DEFAULT_LAUNCHDARKLY_HOST
	}
	scheme = "https"
	lower := strings.ToLower(host)
	switch {
	case strings.HasPrefix(lower, "http://"):
		scheme, host = "http", host[len("http://"):]
	case strings.HasPrefix(lower, "https://"):
		host = host[len("https://"):]
	}
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	if host == "" {
		return parseAPIHost("")
	}
	return scheme, host
}

// canonicalAPIHost is the form of api_host the Client stores: the bare
// host[:port] for https, as the provider has always stored it, and
// http://host[:port] when plain HTTP was asked for, so the scheme survives
// into the clients and raw HTTP requests built from it.
func canonicalAPIHost(apiHost string) string {
	scheme, host := parseAPIHost(apiHost)
	if scheme == "http" {
		return "http://" + host
	}
	return host
}

// apiBaseURL returns scheme://host[:port] for api_host, with no trailing
// slash, for raw HTTP requests the generated API client cannot make.
func apiBaseURL(apiHost string) string {
	scheme, host := parseAPIHost(apiHost)
	return (&url.URL{Scheme: scheme, Host: host}).String()
}

func newLDClientConfig(apiHost string, httpTimeoutSeconds int, apiVersion string, retryPolicy retryablehttp.CheckRetry) *ldapi.Configuration {
	cfg := ldapi.NewConfiguration()
	// The generated client builds each URL from its default https server and
	// then overrides the host and scheme with these.
	cfg.Scheme, cfg.Host = parseAPIHost(apiHost)
	cfg.DefaultHeader = make(map[string]string)
	cfg.UserAgent = fmt.Sprintf("launchdarkly-terraform-provider/%s", version)
	cfg.HTTPClient = newRetryableClient(retryPolicy)
	cfg.HTTPClient.Timeout = time.Duration(httpTimeoutSeconds) * time.Second
	// Views beta endpoints pass LDAPIVersion explicitly per request in the generated client.
	// Setting a default beta API version header here would duplicate LD-API-Version.
	if apiVersion != "" && apiVersion != "beta" {
		cfg.AddDefaultHeader("LD-API-Version", apiVersion)
	}
	return cfg
}

func baseNewClient(token string, apiHost string, oauth bool, httpTimeoutSeconds int, apiVersion string, maxConcurrent int) (*Client, error) {
	if token == "" {
		return nil, errors.New("token cannot be empty")
	}

	standardConfig := newLDClientConfig(apiHost, httpTimeoutSeconds, apiVersion, standardRetryPolicy)
	configWith404Retries := newLDClientConfig(apiHost, httpTimeoutSeconds, apiVersion, retryPolicyWith404Retries)

	ctx := context.WithValue(context.Background(), ldapi.ContextAPIKeys, map[string]ldapi.APIKey{
		"ApiKey": {
			Key: token,
		}})
	if oauth {
		// v22 removed ContextAccessToken; OAuth tokens use the same Authorization header.
		ctx = context.WithValue(context.Background(), ldapi.ContextAPIKeys, map[string]ldapi.APIKey{
			"ApiKey": {
				Key: token,
			},
		})
	}

	// TODO: remove this once we get the go client reset endpoint fixed
	fallbackClient := newRetryableClient(standardRetryPolicy)
	fallbackClient.Timeout = time.Duration(5 * time.Second)

	return &Client{
		apiKey:         token,
		apiHost:        canonicalAPIHost(apiHost),
		ld:             ldapi.NewAPIClient(standardConfig),
		ld404Retry:     ldapi.NewAPIClient(configWith404Retries),
		ctx:            ctx,
		fallbackClient: fallbackClient,
		semaphore:      semaphore.NewWeighted(int64(maxConcurrent)),
		httpTimeout:    httpTimeoutSeconds,
		maxConcurrency: maxConcurrent,
	}, nil
}

func newRetryableClient(retryPolicy retryablehttp.CheckRetry) *http.Client {
	retryClient := retryablehttp.NewClient()
	retryClient.RetryWaitMin = RETRY_WAIT_MIN
	retryClient.RetryWaitMax = RETRY_WAIT_MAX
	retryClient.Backoff = backOff
	retryClient.CheckRetry = retryPolicy
	retryClient.RetryMax = MAX_RETRIES
	retryClient.ErrorHandler = retryablehttp.PassthroughErrorHandler

	return retryClient.StandardClient()
}

func backOff(min, max time.Duration, attemptNum int, resp *http.Response) time.Duration {
	if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
		sleepStr := resp.Header.Get("X-RateLimit-Reset")
		if sleep, err := strconv.ParseInt(sleepStr, 10, 64); err == nil {
			resetTime := time.Unix(0, sleep*int64(time.Millisecond))
			sleepDuration := time.Until(resetTime)

			// We have observed situations where LD-s retry header results in a negative sleep duration. In this case,
			// multiply the duration by -1 and add jitter
			if sleepDuration <= 0 {
				log.Printf("[DEBUG] received a negative rate limit retry duration of %s.", sleepDuration)
				sleepDuration = -1 * sleepDuration
			}

			return sleepDuration + getRandomSleepDuration(sleepDuration)
		}
	}

	backoffTime := math.Pow(2, float64(attemptNum)) * float64(min)
	sleep := time.Duration(backoffTime)
	if float64(sleep) != backoffTime || sleep > max {
		sleep = max
	}
	return sleep
}

func standardRetryPolicy(ctx context.Context, resp *http.Response, err error) (bool, error) {
	return retryablehttp.DefaultRetryPolicy(ctx, resp, err)
}

// retryPolicyWith404Retries extends our standard retryPolicy but also retries 404s (with exponential backoff).
// This should be used sparingly as 404 typically denote the resource has been deleted. sc-218015
func retryPolicyWith404Retries(ctx context.Context, resp *http.Response, err error) (bool, error) {
	retry, retryErr := standardRetryPolicy(ctx, resp, err)
	if !retry && retryErr == nil && err == nil && resp.StatusCode == http.StatusNotFound {
		log.Println("[DEBUG] received a 404 from LaunchDarkly. Retrying.")
		return true, nil
	}

	return retry, retryErr
}
