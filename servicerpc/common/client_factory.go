// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package common

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/client"
	"github.com/routerarchitects/ow-common-mods/servicediscovery"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

type ServiceInstance struct {
	Key             string
	PrivateEndPoint string
}

type ServiceResolver interface {
	Resolve(serviceName string) (*ServiceInstance, error)
}

// ServiceInstanceLister is the optional resolver capability used by PinEndpoint.
type ServiceInstanceLister interface {
	ListInstances(serviceName string) ([]ServiceInstance, error)
}

type Response interface {
	StatusCode() int
	Body() []byte
	Close()
}

type Requester interface {
	Send(ctx context.Context, method, url string, headers map[string]string, body []byte) (Response, error)
}

type discoveryResolver struct {
	discovery *servicediscovery.Discovery
}

type pinnedResolver struct {
	serviceName string
	instance    ServiceInstance
}

func (r pinnedResolver) Resolve(serviceName string) (*ServiceInstance, error) {
	if serviceName != r.serviceName {
		return nil, apperror.New(apperror.CodeInvalidInput, "requested service does not match the pinned service")
	}
	return &r.instance, nil
}

func NewDiscoveryResolver(discovery *servicediscovery.Discovery) ServiceResolver {
	return &discoveryResolver{discovery: discovery}
}

func (r *discoveryResolver) Resolve(serviceName string) (*ServiceInstance, error) {
	store, err := r.store()
	if err != nil {
		return nil, err
	}
	instance := store.GetServiceInstances(serviceName)
	if instance == nil {
		return nil, apperror.New(apperror.CodeNotFound, "service instance not found")
	}

	return &ServiceInstance{
		Key:             instance.Key,
		PrivateEndPoint: instance.PrivateEndPoint,
	}, nil
}

func (r *discoveryResolver) ListInstances(serviceName string) ([]ServiceInstance, error) {
	store, err := r.store()
	if err != nil {
		return nil, err
	}
	instances := store.GetAllServiceInstances(serviceName)
	services := make([]ServiceInstance, len(instances))
	for i, instance := range instances {
		services[i] = ServiceInstance{Key: instance.Key, PrivateEndPoint: instance.PrivateEndPoint}
	}
	return services, nil
}

func (r *discoveryResolver) store() (servicediscovery.Store, error) {
	if r.discovery == nil {
		return nil, apperror.New(apperror.CodeInternal, "service discovery is not configured")
	}

	store := r.discovery.Store()
	if store == nil {
		return nil, apperror.New(apperror.CodeInternal, "service discovery store is not configured")
	}
	return store, nil
}

type FiberRequester struct {
	client *client.Client
}

func NewFiberRequester(tlsRootCA string) (*FiberRequester, error) {
	fiberClient := client.New()

	if strings.TrimSpace(tlsRootCA) != "" {
		pemBytes, err := os.ReadFile(tlsRootCA)
		if err != nil {
			return nil, apperror.Wrap(apperror.CodeInternal, fmt.Sprintf("read TLS root CA %q", tlsRootCA), err)
		}

		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, apperror.New(apperror.CodeInternal, fmt.Sprintf("parse TLS root CA %q: invalid PEM", tlsRootCA))
		}
		fiberClient.TLSConfig().RootCAs = pool
	}

	return &FiberRequester{client: fiberClient}, nil
}

func (r *FiberRequester) Send(ctx context.Context, method, url string, headers map[string]string, body []byte) (Response, error) {
	req := r.client.R().
		SetContext(ctx).
		SetMethod(method).
		SetURL(url)

	for k, v := range headers {
		req = req.SetHeader(k, v)
	}
	if len(body) > 0 {
		req = req.SetRawBody(body)
	}

	resp, err := req.Send()
	if err != nil {
		return nil, err
	}
	return resp, nil
}

type ServiceRPCBase struct {
	resolver     ServiceResolver
	requester    Requester
	internalName string
	logger       *slog.Logger
}

// NewServiceRPCBase builds the default RPC base using service discovery resolver
// and Fiber requester.
//
// Callers are expected to pass a context with timeout/deadline to every client
// API method; this module does not impose an internal request timeout.
func NewServiceRPCBase(
	discovery *servicediscovery.Discovery,
	tlsRootCA string,
	internalName string,
	logger *slog.Logger,
) (*ServiceRPCBase, error) {
	if discovery == nil {
		return nil, apperror.New(apperror.CodeInvalidInput, "discovery is required.")
	}
	requester, err := NewFiberRequester(tlsRootCA)
	if err != nil {
		return nil, err
	}
	return NewServiceRPCBaseWithDeps(NewDiscoveryResolver(discovery), requester, internalName, logger)
}

func NewServiceRPCBaseWithDeps(
	resolver ServiceResolver,
	requester Requester,
	internalName string,
	logger *slog.Logger,
) (*ServiceRPCBase, error) {
	if resolver == nil {
		return nil, apperror.New(apperror.CodeInvalidInput, "service resolver is required")
	}
	if requester == nil {
		return nil, apperror.New(apperror.CodeInvalidInput, "requester is required")
	}
	if strings.TrimSpace(internalName) == "" {
		return nil, apperror.New(apperror.CodeInvalidInput, "internalName is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &ServiceRPCBase{
		resolver:     resolver,
		requester:    requester,
		internalName: internalName,
		logger:       logger,
	}, nil
}

func (s *ServiceRPCBase) Logger() *slog.Logger {
	if s == nil || s.logger == nil {
		return slog.Default()
	}
	return s.logger
}

// Pin resolves one instance and returns an RPC base that keeps its endpoint
// and key together for a bounded series of requests.
//
// Pinning provides endpoint and API-key consistency only. It does not provide
// database snapshot isolation, automatic failover, or API-key refresh.
func (s *ServiceRPCBase) Pin(serviceName string) (*ServiceRPCBase, error) {
	if s == nil {
		return nil, apperror.New(apperror.CodeInternal, "service rpc base is nil")
	}
	if strings.TrimSpace(serviceName) == "" {
		return nil, apperror.New(apperror.CodeInvalidInput, "serviceName is required")
	}
	service, err := s.resolveService(serviceName)
	if err != nil {
		return nil, err
	}
	return s.pinInstance(serviceName, *service), nil
}

// PinEndpoint pins a discovered private HTTPS endpoint and its associated API
// key when exactly one instance matches. The resolver must implement
// ServiceInstanceLister. Only trailing slashes are ignored when comparing the
// supplied and discovered URLs.
func (s *ServiceRPCBase) PinEndpoint(ctx context.Context, serviceName, privateEndpoint string) (*ServiceRPCBase, error) {
	if s == nil {
		return nil, apperror.New(apperror.CodeInternal, "service rpc base is nil")
	}
	if ctx == nil {
		return nil, apperror.New(apperror.CodeInvalidInput, "context is required")
	}
	if strings.TrimSpace(serviceName) == "" {
		return nil, apperror.New(apperror.CodeInvalidInput, "serviceName is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, privateRequestError(ctx, err)
	}
	targetURL := parsePrivateHTTPSURL(privateEndpoint)
	if targetURL == nil || strings.ContainsFunc(privateEndpoint, unicode.IsSpace) {
		return nil, apperror.New(apperror.CodeInvalidInput, "private endpoint must be an HTTPS URL without whitespace, credentials, query, or fragment")
	}
	if port := targetURL.Port(); port != "" || strings.HasSuffix(targetURL.Host, ":") {
		if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 {
			return nil, apperror.New(apperror.CodeInvalidInput, "private endpoint port must be between 1 and 65535")
		}
	}
	lister, ok := s.resolver.(ServiceInstanceLister)
	if !ok {
		return nil, apperror.New(apperror.CodeInternal, "service resolver does not list instances")
	}
	instances, err := lister.ListInstances(serviceName)
	if err != nil || ctx.Err() != nil {
		return nil, privateDiscoveryError(ctx, err, true)
	}
	endpoint := strings.TrimRight(privateEndpoint, "/")
	var match *ServiceInstance
	for _, instance := range instances {
		if strings.TrimRight(instance.PrivateEndPoint, "/") != endpoint {
			continue
		}
		if match != nil {
			return nil, apperror.New(apperror.CodeConflict, "private endpoint matches multiple discovered service instances")
		}
		match = &instance
	}
	if match == nil {
		return nil, apperror.New(apperror.CodeNotFound, "private endpoint not found in service discovery")
	}
	return s.pinInstance(serviceName, *match), nil
}

func (s *ServiceRPCBase) pinInstance(serviceName string, instance ServiceInstance) *ServiceRPCBase {
	pinned := *s
	pinned.resolver = pinnedResolver{serviceName: serviceName, instance: instance}
	return &pinned
}

// Send dispatches a request to the discovered service endpoint.
//
// The provided ctx must include timeout/deadline from the caller. This function
// uses caller context as the single source of cancellation/timeout behavior.
func (s *ServiceRPCBase) Send(ctx context.Context, method string, endpoint string, body io.Reader, serviceName string) (Response, error) {
	return s.send(ctx, method, endpoint, body, serviceName, callOptions{})
}

// SendPrivate dispatches a request to a discovered HTTPS private endpoint.
// The default identity is the caller service. WithBearerToken selects user identity.
func (s *ServiceRPCBase) SendPrivate(ctx context.Context, method, endpoint string, body io.Reader, serviceName string, opts ...CallOption) (Response, error) {
	options := callOptions{privateHTTPS: true}
	for _, opt := range opts {
		if opt == nil {
			return nil, apperror.New(apperror.CodeInvalidInput, "call option is nil")
		}
		if err := opt(&options); err != nil {
			return nil, err
		}
	}
	return s.send(ctx, method, endpoint, body, serviceName, options)
}

func (s *ServiceRPCBase) send(ctx context.Context, method, endpoint string, body io.Reader, serviceName string, options callOptions) (Response, error) {
	if s == nil {
		return nil, apperror.New(apperror.CodeInternal, "service rpc base is nil")
	}
	if ctx == nil {
		return nil, apperror.New(apperror.CodeInvalidInput, "context is required")
	}
	if strings.TrimSpace(method) == "" {
		return nil, apperror.New(apperror.CodeInvalidInput, "http method is required")
	}
	if strings.TrimSpace(endpoint) == "" {
		return nil, apperror.New(apperror.CodeInvalidInput, "endpoint is required")
	}
	if strings.TrimSpace(serviceName) == "" {
		return nil, apperror.New(apperror.CodeInvalidInput, "serviceName is required")
	}
	if err := ctx.Err(); options.privateHTTPS && err != nil {
		return nil, privateRequestError(ctx, err)
	}

	service, err := s.resolveService(serviceName)
	if err != nil {
		if options.privateHTTPS {
			return nil, PrivateDiscoveryError(ctx, err)
		}
		return nil, err
	}
	requestURL := strings.TrimSuffix(service.PrivateEndPoint, "/") + endpoint
	if options.privateHTTPS {
		requestURL, err = privateRequestURL(service.PrivateEndPoint, endpoint)
		if err != nil {
			return nil, err
		}
	}

	var rawBody []byte

	if body != nil {
		var readErr error
		rawBody, readErr = io.ReadAll(body)
		if readErr != nil {
			return nil, apperror.Wrap(apperror.CodeInternal, "failed to read request body", readErr)
		}
	}

	headers := make(map[string]string, 3)
	if options.bearerToken != "" {
		headers["Authorization"] = "Bearer " + options.bearerToken
	} else {
		headers["X-API-KEY"] = service.Key
		headers["X-INTERNAL-NAME"] = s.internalName
	}
	if len(rawBody) > 0 {
		headers[fiber.HeaderContentType] = fiber.MIMEApplicationJSON
	}

	if err := ctx.Err(); options.privateHTTPS && err != nil {
		return nil, privateRequestError(ctx, err)
	}

	resp, sendErr := s.requester.Send(ctx, method, requestURL, headers, rawBody)
	if sendErr != nil {
		if options.privateHTTPS {
			if resp != nil {
				resp.Close()
			}
			return nil, privateRequestError(ctx, sendErr)
		}
		if errors.Is(sendErr, context.Canceled) || errors.Is(sendErr, context.DeadlineExceeded) {
			return nil, apperror.WrapWithMeta(apperror.CodeTimeout, "request timeout", sendErr, map[string]any{
				"endpoint":    endpoint,
				"serviceName": serviceName,
			})
		}
		var appErr *apperror.Error
		if errors.As(sendErr, &appErr) {
			return nil, sendErr
		}
		return nil, apperror.Wrap(apperror.CodeInternal, fmt.Sprintf("%s request failed", serviceName), sendErr)
	}

	return resp, nil
}

func privateRequestURL(baseURL, endpoint string) (string, error) {
	if parsePrivateHTTPSURL(baseURL) == nil {
		return "", apperror.New(apperror.CodeInternal, "discovered private endpoint must be an HTTPS URL without credentials, query, or fragment")
	}
	if !strings.HasPrefix(endpoint, "/") || strings.HasPrefix(endpoint, "//") {
		return "", apperror.New(apperror.CodeInvalidInput, "endpoint must be an absolute URL path")
	}
	return strings.TrimRight(baseURL, "/") + endpoint, nil
}

func parsePrivateHTTPSURL(baseURL string) *url.URL {
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(baseURL, "#") {
		return nil
	}
	return parsed
}

func contextCauseError(ctx context.Context, err error) error {
	if err == nil {
		err = ctx.Err()
	}
	cause := context.Cause(ctx)
	if cause == nil || errors.Is(err, cause) {
		return err
	}
	// Preserve both the standard context sentinel and any custom context.Cause.
	return errors.Join(err, cause)
}

// PrivateDiscoveryError normalizes service discovery failures for private
// service clients: timeout/cancellation and internal codes are preserved,
// while CodeNotFound, CodeInvalidInput, or unknown resolver failures map to CodeInternal.
func PrivateDiscoveryError(ctx context.Context, err error) error {
	return privateDiscoveryError(ctx, err, false)
}

func privateDiscoveryError(ctx context.Context, err error, preserveCause bool) error {
	if ctx != nil && ctx.Err() != nil {
		return privateRequestError(ctx, ctx.Err())
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || apperror.CodeOf(err) == apperror.CodeTimeout {
		if apperror.CodeOf(err) == apperror.CodeTimeout {
			return err
		}
		return privateRequestError(ctx, err)
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return apperror.New(apperror.CodeTimeout, "service discovery timed out")
	}
	if apperror.CodeOf(err) == apperror.CodeInternal {
		return err
	}
	// Reserve CodeNotFound for upstream HTTP 404 responses and CodeInvalidInput for caller validation.
	if preserveCause {
		return apperror.Wrap(apperror.CodeInternal, "service discovery failed", err)
	}
	return apperror.New(apperror.CodeInternal, fmt.Sprintf("service discovery failed: %s", err.Error()))
}

func privateRequestError(ctx context.Context, err error) error {
	if ctx != nil && errors.Is(err, client.ErrTimeoutOrCancel) && ctx.Err() != nil {
		err = ctx.Err()
	}
	switch {
	case errors.Is(err, context.Canceled):
		cause := context.Canceled
		if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
			cause = contextCauseError(ctx, ctx.Err())
		}
		return apperror.Wrap(apperror.CodeTimeout, "private request canceled", cause)
	case errors.Is(err, context.DeadlineExceeded):
		cause := context.DeadlineExceeded
		if ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			cause = contextCauseError(ctx, ctx.Err())
		}
		return apperror.Wrap(apperror.CodeTimeout, "private request deadline exceeded", cause)
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return apperror.New(apperror.CodeTimeout, "private request timed out")
	}
	if apperror.CodeOf(err) == apperror.CodeTimeout {
		return apperror.New(apperror.CodeTimeout, "private request timed out")
	}
	// A transport error can contain request or response details. Normalize to
	// CodeInternal with a fixed message so HTTP-specific codes only come from
	// actual HTTP responses and credentials stay out of error logs.
	return apperror.New(apperror.CodeInternal, "private request failed")
}

func (s *ServiceRPCBase) resolveService(serviceName string) (*ServiceInstance, error) {
	if s.resolver == nil {
		return nil, apperror.New(apperror.CodeInternal, "service resolver is not configured")
	}

	instance, err := s.resolver.Resolve(serviceName)
	if err != nil {
		return nil, err
	}
	if instance == nil {
		return nil, apperror.New(apperror.CodeInternal, "service resolver returned no instance")
	}
	return instance, nil
}
