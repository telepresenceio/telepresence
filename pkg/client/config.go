package client

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"google.golang.org/protobuf/types/known/durationpb"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"

	"github.com/telepresenceio/clog"
	"github.com/telepresenceio/telepresence/rpc/v2/daemon"
	"github.com/telepresenceio/telepresence/v2/pkg/errcat"
	"github.com/telepresenceio/telepresence/v2/pkg/filelocation"
	json2 "github.com/telepresenceio/telepresence/v2/pkg/json"
)

type DefaultsAware interface {
	defaults() DefaultsAware
	IsZero() bool
	MarshalJSONTo(out *jsontext.Encoder) error
	UnmarshalJSONFrom(in *jsontext.Decoder) error
}

func jsonName(f reflect.StructField) string {
	if !f.IsExported() {
		return ""
	}
	if jt := f.Tag.Get("json"); len(jt) > 0 {
		if jt == "-" {
			return ""
		}
		if ci := strings.IndexByte(jt, ','); ci > 0 {
			return jt[:ci]
		}
		return jt
	}
	return f.Name
}

// mapWithoutDefaults returns a map with all values in the given struct that are not equal to their corresponding default value.
func mapWithoutDefaults[T DefaultsAware](sourceStruct T) map[string]any {
	m := make(map[string]any)
	sv := reflect.ValueOf(sourceStruct).Elem()
	dv := reflect.ValueOf(sourceStruct.defaults()).Elem()
	vt := sv.Type()
	for _, f := range reflect.VisibleFields(vt) {
		if n := jsonName(f); n != "" {
			sf := sv.FieldByIndex(f.Index).Interface()
			if !reflect.DeepEqual(sf, dv.FieldByIndex(f.Index).Interface()) {
				m[n] = sf
			}
		}
	}
	return m
}

// mapWithoutDefaults will merge non-default values from sourceStruct into targetStruct.
func mergeNonDefaults[T DefaultsAware](targetStruct T, sourceStruct T) {
	tv := reflect.ValueOf(targetStruct).Elem()
	sv := reflect.ValueOf(sourceStruct).Elem()
	dv := reflect.ValueOf(targetStruct.defaults()).Elem()
	vt := tv.Type()
	for _, f := range reflect.VisibleFields(vt) {
		if jsonName(f) != "" {
			sf := sv.FieldByIndex(f.Index)
			if !reflect.DeepEqual(sf.Interface(), dv.FieldByIndex(f.Index).Interface()) {
				tv.FieldByIndex(f.Index).Set(sf)
			}
		}
	}
}

// isDefault returns true if the given struct is equal to its default.
func isDefault[T DefaultsAware](sourceStruct T) bool {
	return reflect.DeepEqual(sourceStruct, sourceStruct.defaults())
}

const ConfigFile = "config.yml"

// UsageOptOutFile is the name of an empty marker file placed in
// AppSystemConfigDir by the platform installers (or by an administrator) to
// disable anonymous usage reporting machine-wide. Its presence overrides any
// usage.enabled setting in config.yml. The CLI/user daemon does not write to
// it; it is purely an out-of-band switch the installers can manage
// declaratively without parsing or rewriting YAML.
const UsageOptOutFile = "usage-opt-out"

// DefaultVirtualSubnet returns the platform default IPv4 virtual subnet. It is the
// value that Routing().VirtualSubnet defaults to, and serves as the IPv4 source for
// proxy-via virtual IPs when the configured VirtualSubnet is an IPv6 prefix.
func DefaultVirtualSubnet() netip.Prefix {
	return defaultVirtualSubnet
}

type Config interface {
	fmt.Stringer
	Base() *config
	Cluster() *Cluster
	DNS() *DNS
	Docker() *Docker
	Grpc() *Grpc
	Helm() *Helm
	Intercept() *Intercept
	Images() *Images
	LogLevels() *LogLevels
	NodeAgent() *NodeAgent
	Routing() *Routing
	Timeouts() *Timeouts
	Usage() *Usage

	MarshalYAML() ([]byte, error)
	OSSpecific() *OSSpecificConfig
	DestructiveMerge(Config)
	Merge(priority Config) Config
}

// config contains all configuration values for the telepresence CLI.
type config struct {
	OSSpecificConfig ``
	ClusterV         Cluster   `json:"cluster,omitzero"`
	DNSV             DNS       `json:"dns,omitzero"`
	DockerV          Docker    `json:"docker,omitzero"`
	GrpcV            Grpc      `json:"grpc,omitzero"`
	HelmV            Helm      `json:"helm,omitzero"`
	ImagesV          Images    `json:"images,omitzero"`
	InterceptV       Intercept `json:"intercept,omitzero"`
	LogLevelsV       LogLevels `json:"logLevels,omitzero"`
	NodeAgentV       NodeAgent `json:"nodeAgent,omitzero"`
	RoutingV         Routing   `json:"routing,omitzero"`
	TimeoutsV        Timeouts  `json:"timeouts,omitzero"`
	UsageV           Usage     `json:"usage,omitzero"`
}

func (c *config) OSSpecific() *OSSpecificConfig {
	return &c.OSSpecificConfig
}

func (c *config) Base() *config {
	return c
}

func (c *config) Timeouts() *Timeouts {
	return &c.TimeoutsV
}

func (c *config) LogLevels() *LogLevels {
	return &c.LogLevelsV
}

func (c *config) Images() *Images {
	return &c.ImagesV
}

func (c *config) Grpc() *Grpc {
	return &c.GrpcV
}

func (c *config) Intercept() *Intercept {
	return &c.InterceptV
}

func (c *config) NodeAgent() *NodeAgent {
	return &c.NodeAgentV
}

func (c *config) Cluster() *Cluster {
	return &c.ClusterV
}

func (c *config) Docker() *Docker {
	return &c.DockerV
}

func (c *config) DNS() *DNS {
	return &c.DNSV
}

func (c *config) Routing() *Routing {
	return &c.RoutingV
}

func (c *config) Helm() *Helm {
	return &c.HelmV
}

func (c *config) Usage() *Usage {
	return &c.UsageV
}

func (c *config) MarshalYAML() ([]byte, error) {
	data, err := json2.Marshal(c)
	if err == nil {
		data, err = yaml.JSONToYAML(data)
	}
	return data, err
}

func UnmarshalJSONConfig(data []byte, rejectUnknown bool) (Config, error) {
	cfg := GetDefaultConfig()
	if err := json2.Unmarshal(data, cfg, rejectUnknown); err != nil {
		return nil, err
	}
	return cfg, nil
}

func ParseConfigYAML(ctx context.Context, path string, data []byte) (Config, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return GetDefaultConfig(), nil
	}
	data, err := yaml.YAMLToJSON(data)
	if err != nil {
		return nil, err
	}
	cfg, err := UnmarshalJSONConfig(data, true)
	if err != nil {
		var semanticErr *json.SemanticError
		if errors.As(err, &semanticErr) && strings.Contains(semanticErr.Error(), "unknown object member name ") {
			s := semanticErr.Error()
			// Strip unnecessarily verbose text from the message, but retain the type.
			if m := regexp.MustCompile(`json:.+ of type (.*)$`).FindStringSubmatch(s); len(m) == 2 {
				s = m[1]
			}
			clog.Errorf(ctx, "%s: %v", path, s)
			cfg, err = UnmarshalJSONConfig(data, false)
		}
		if err != nil {
			return nil, err
		}
	}
	if cfg.Timeouts().PrivateTrafficAgentArrival != 0 {
		clog.Warnf(ctx, "please use Helm chart setting timeouts.agentArrival instead of deprecated timeouts.trafficAgentArrival")
	}
	if cfg.Routing().VirtualSubnet == defaultVirtualSubnet && cfg.Cluster().OldVirtualIPSubnet != "" {
		clog.Warnf(ctx, "please use routing.VirtualSubnet instead of deprecated deprecated cluster.VirtualIPSubnet")
		sn, err := netip.ParsePrefix(cfg.Cluster().OldVirtualIPSubnet)
		if err != nil {
			return nil, fmt.Errorf("unable to parse deprecated cluster.VirtualIPSubnet: %w", err)
		}
		cfg.Routing().VirtualSubnet = sn
	}
	if r := cfg.Routing(); r.RecursionBlockDuration > 0 || r.RecursionBlockTreads > 0 {
		clog.Warnf(ctx, "routing.recursionBlockDuration and routing.recursionBlockTreads are deprecated and no longer used; "+
			"use the route-controller DaemonSet instead (see docs/reference/route-controller.md)")
	}
	return cfg, nil
}

// DestructiveMerge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (c *config) DestructiveMerge(lc Config) {
	c.OSSpecificConfig.Merge(lc.OSSpecific())
	c.TimeoutsV.merge(lc.Timeouts())
	c.LogLevelsV.merge(lc.LogLevels())
	c.ImagesV.merge(lc.Images())
	c.GrpcV.merge(lc.Grpc())
	c.InterceptV.merge(lc.Intercept())
	c.NodeAgentV.merge(lc.NodeAgent())
	c.ClusterV.merge(lc.Cluster())
	c.DockerV.merge(lc.Docker())
	c.DNSV.merge(lc.DNS())
	c.RoutingV.merge(lc.Routing())
	c.HelmV.merge(lc.Helm())
	c.UsageV.merge(lc.Usage())
}

func (c *config) Merge(lc Config) Config {
	cfg := getDefaultConfig()
	*cfg = *c
	cfg.DestructiveMerge(lc)
	return cfg
}

func (c *config) String() string {
	y, _ := c.MarshalYAML()
	return string(y)
}

// WatchConfig uses a file system watcher that receives events when the configuration changes
// and calls the given function when that happens.
func WatchConfig(c context.Context, onReload func(context.Context) error) error {
	configFile := GetConfigFile(c)
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()

	// The directory containing the config file must be watched because editing
	// the file will typically end with renaming the original and then creating
	// a new file. A watcher that follows the inode will not see when the new
	// file is created.
	if err = watcher.Add(filepath.Dir(configFile)); err != nil {
		return err
	}

	// The delay timer will initially sleep forever. It's reset to a very short
	// delay when the file is modified.
	delay := time.AfterFunc(time.Duration(math.MaxInt64), func() {
		cfg, err := LoadConfig(c)
		if err != nil {
			clog.Error(c, err)
		} else {
			ReplaceConfig(c, cfg)
			err = onReload(c)
		}
		if err != nil {
			clog.Error(c, err)
		}
	})
	defer delay.Stop()

	for {
		select {
		case <-c.Done():
			return nil
		case err = <-watcher.Errors:
			clog.Error(c, err)
		case event := <-watcher.Events:
			if event.Op&(fsnotify.Write|fsnotify.Create) != 0 && event.Name == configFile {
				// The config file was created or modified. Let's defer the load just a little bit
				// in case there are more modifications (a write out with vi will typically cause
				// one CREATE event and at least one WRITE event).
				delay.Reset(5 * time.Millisecond)
			}
		}
	}
}

type Timeouts struct {
	// These all nave names starting with "Private" because we "want" them to be unexported to force you to
	// use .TimeoutContext(), but we dont' want them to be hidden from the JSON/YAML engines.

	PrivateClusterConnect        time.Duration `json:"clusterConnect"`
	PrivateConnectivityCheck     time.Duration `json:"connectivityCheck"`
	PrivateEndpointDial          time.Duration `json:"endpointDial"`
	PrivateHelm                  time.Duration `json:"helm"`
	PrivateIntercept             time.Duration `json:"intercept"`
	PrivateInterceptEndpointDial time.Duration `json:"interceptEndpointDial"`
	PrivateRoundtripLatency      time.Duration `json:"roundtripLatency"`
	PrivateProxyDial             time.Duration `json:"proxyDial"`
	PrivateTrafficAgentConnect   time.Duration `json:"trafficAgentConnect"`
	PrivateTrafficManagerAPI     time.Duration `json:"trafficManagerAPI"`
	PrivateTrafficManagerConnect time.Duration `json:"trafficManagerConnect"`
	PrivateTrafficAgentArrival   time.Duration `json:"trafficAgentArrival"` // Deprecated.
	PrivateFtpReadWrite          time.Duration `json:"ftpReadWrite"`
	PrivateFtpShutdown           time.Duration `json:"ftpShutdown"`
	PrivateContainerShutdown     time.Duration `json:"containerShutdown"`
}

type TimeoutID int

const (
	// TimeoutClusterConnect is the maximum time to wait for a connection to the cluster to be established.
	TimeoutClusterConnect TimeoutID = iota

	// TimeoutConnectivityCheck timeout used when checking if the cluster is already proxied on the workstation.
	TimeoutConnectivityCheck

	// TimeoutEndpointDial is how long to wait for a Dial to a service for which the IP is known.
	TimeoutEndpointDial

	// TimeoutHelm is how long to wait for any helm operation.
	TimeoutHelm

	// TimeoutIntercept is the time to wait for an intercept after the agents has been installed.
	TimeoutIntercept

	// TimeoutInterceptEndpointDial is how long an intercepted agent should wait for the client to dial the local endpoint.
	TimeoutInterceptEndpointDial

	// TimeoutProxyDial is how long to wait for the proxy to establish an outbound connection.
	TimeoutProxyDial

	// TimeoutRoundtripLatency is how much to add to the EndpointDial timeout when establishing a remote connection.
	TimeoutRoundtripLatency

	// TimeoutTrafficAgentConnect is how long to wait for a direct connection to an agent pod.
	TimeoutTrafficAgentConnect

	// TimeoutTrafficManagerAPI is how long to wait for the traffic-manager API to connect.
	TimeoutTrafficManagerAPI

	// TimeoutTrafficManagerConnect is how long to wait for the initial port-forwards to the traffic-manager.
	TimeoutTrafficManagerConnect

	// TimeoutFtpReadWrite read/write timeout used by the fuseftp client.
	TimeoutFtpReadWrite

	// TimeoutFtpShutdown max time to wait for the fuseftp client to complete pending operations before forcing termination.
	TimeoutFtpShutdown

	// TimeoutContainerShutdown max time to wait for a docker container to stop before forcing termination.
	TimeoutContainerShutdown
)

type timeoutContext struct {
	context.Context
	timeoutID  TimeoutID
	timeoutVal time.Duration
}

func (ctx *timeoutContext) Err() error {
	err := ctx.Context.Err()
	if errors.Is(err, context.DeadlineExceeded) {
		err = timeoutError{
			timeoutID:  ctx.timeoutID,
			timeoutVal: ctx.timeoutVal,
			configFile: GetConfigFile(ctx),
			err:        err,
		}
	}
	return err
}

func (t *Timeouts) Get(timeoutID TimeoutID) time.Duration {
	var timeoutVal time.Duration
	switch timeoutID {
	case TimeoutClusterConnect:
		timeoutVal = t.PrivateClusterConnect
	case TimeoutConnectivityCheck:
		timeoutVal = t.PrivateConnectivityCheck
	case TimeoutEndpointDial:
		timeoutVal = t.PrivateEndpointDial
	case TimeoutHelm:
		timeoutVal = t.PrivateHelm
	case TimeoutIntercept:
		timeoutVal = t.PrivateIntercept
	case TimeoutInterceptEndpointDial:
		timeoutVal = t.PrivateInterceptEndpointDial
	case TimeoutProxyDial:
		timeoutVal = t.PrivateProxyDial
	case TimeoutRoundtripLatency:
		timeoutVal = t.PrivateRoundtripLatency
	case TimeoutTrafficAgentConnect:
		timeoutVal = t.PrivateTrafficAgentConnect
	case TimeoutTrafficManagerAPI:
		timeoutVal = t.PrivateTrafficManagerAPI
	case TimeoutTrafficManagerConnect:
		timeoutVal = t.PrivateTrafficManagerConnect
	case TimeoutFtpReadWrite:
		timeoutVal = t.PrivateFtpReadWrite
	case TimeoutFtpShutdown:
		timeoutVal = t.PrivateFtpShutdown
	case TimeoutContainerShutdown:
		timeoutVal = t.PrivateContainerShutdown
	default:
		panic("invalid TimeoutID")
	}
	return timeoutVal
}

// TimeoutContext returns a context with the timeout that is configured for the given timeoutID and a cancel function.
// The context will be canceled if:
//
//   - the timeout is reached
//   - the cancel function is called
//   - the parent context is canceled
func (t *Timeouts) TimeoutContext(ctx context.Context, timeoutID TimeoutID) (context.Context, context.CancelFunc) {
	timeoutVal := t.Get(timeoutID)
	ctx, cancel := context.WithTimeout(ctx, timeoutVal)
	return &timeoutContext{
		Context:    ctx,
		timeoutID:  timeoutID,
		timeoutVal: timeoutVal,
	}, cancel
}

type timeoutError struct {
	timeoutID  TimeoutID
	timeoutVal time.Duration
	configFile string
	err        error
}

func (e timeoutError) Error() string {
	var yamlName, humanName string
	switch e.timeoutID {
	case TimeoutClusterConnect:
		yamlName = "clusterConnect"
		humanName = "cluster connect"
	case TimeoutConnectivityCheck:
		yamlName = "connectivityCheck"
		humanName = "connectivity check"
	case TimeoutEndpointDial:
		yamlName = "endpointDial"
		humanName = "tunnel endpoint dial with known IP"
	case TimeoutHelm:
		yamlName = "helm"
		humanName = "helm operation"
	case TimeoutIntercept:
		yamlName = "intercept"
		humanName = "intercept"
	case TimeoutInterceptEndpointDial:
		yamlName = "interceptEndpointDial"
		humanName = "intercept local endpoint dial"
	case TimeoutProxyDial:
		yamlName = "proxyDial"
		humanName = "proxy dial"
	case TimeoutRoundtripLatency:
		yamlName = "roundtripDelay"
		humanName = "additional delay for tunnel roundtrip"
	case TimeoutTrafficAgentConnect:
		yamlName = "trafficAgentConnect"
		humanName = "port-forward connection to a traffic agent"
	case TimeoutTrafficManagerAPI:
		yamlName = "trafficManagerAPI"
		humanName = "traffic manager gRPC API"
	case TimeoutTrafficManagerConnect:
		yamlName = "trafficManagerConnect"
		humanName = "port-forward connection to the traffic manager"
	case TimeoutFtpReadWrite:
		yamlName = "ftpReadWrite"
		humanName = "FTP client read/write"
	case TimeoutFtpShutdown:
		yamlName = "ftpShutdown"
		humanName = "FTP client shutdown grace period"
	case TimeoutContainerShutdown:
		yamlName = "containerShutdown"
		humanName = "Docker container shutdown grace period"
	default:
		panic("should not happen")
	}
	return fmt.Sprintf("the %s timed out.  The current timeout %s can be configured as %q in %q",
		humanName, e.timeoutVal, "timeouts."+yamlName, e.configFile)
}

func (e timeoutError) Unwrap() error {
	return e.err
}

func CheckTimeout(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && (errors.Is(ctxErr, context.DeadlineExceeded) || err == nil) {
		return ctxErr
	}
	return err
}

const (
	defaultTimeoutsClusterConnect        = 20 * time.Second
	defaultTimeoutsConnectivityCheck     = 500 * time.Millisecond
	defaultTimeoutsEndpointDial          = 15 * time.Second
	defaultTimeoutsHelm                  = 30 * time.Second
	defaultTimeoutsIntercept             = 30 * time.Second
	defaultTimeoutsInterceptEndpointDial = 15 * time.Second
	defaultTimeoutsProxyDial             = 5 * time.Second
	defaultTimeoutsRoundtripLatency      = 2 * time.Second
	defaultTimeoutsTrafficAgentConnect   = 15 * time.Second
	defaultTimeoutsTrafficManagerAPI     = 15 * time.Second
	defaultTimeoutsTrafficManagerConnect = 60 * time.Second
	defaultTimeoutsFtpReadWrite          = 1 * time.Minute
	defaultTimeoutsFtpShutdown           = 2 * time.Minute
	defaultTimeoutsContainerShutdown     = 0
	maxTimeoutsConnectivityCheck         = 5 * time.Second
)

var defaultTimeouts = Timeouts{ //nolint:gochecknoglobals // constant
	PrivateClusterConnect:        defaultTimeoutsClusterConnect,
	PrivateConnectivityCheck:     defaultTimeoutsConnectivityCheck,
	PrivateEndpointDial:          defaultTimeoutsEndpointDial,
	PrivateHelm:                  defaultTimeoutsHelm,
	PrivateIntercept:             defaultTimeoutsIntercept,
	PrivateInterceptEndpointDial: defaultTimeoutsInterceptEndpointDial,
	PrivateProxyDial:             defaultTimeoutsProxyDial,
	PrivateRoundtripLatency:      defaultTimeoutsRoundtripLatency,
	PrivateTrafficAgentConnect:   defaultTimeoutsTrafficAgentConnect,
	PrivateTrafficManagerAPI:     defaultTimeoutsTrafficManagerAPI,
	PrivateTrafficManagerConnect: defaultTimeoutsTrafficManagerConnect,
	PrivateFtpReadWrite:          defaultTimeoutsFtpReadWrite,
	PrivateFtpShutdown:           defaultTimeoutsFtpShutdown,
	PrivateContainerShutdown:     defaultTimeoutsContainerShutdown,
}

func (t *Timeouts) defaults() DefaultsAware {
	return &defaultTimeouts
}

// merge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (t *Timeouts) merge(o *Timeouts) {
	mergeNonDefaults(t, o)
	if t.PrivateConnectivityCheck > maxTimeoutsConnectivityCheck {
		t.PrivateConnectivityCheck = maxTimeoutsConnectivityCheck
	}
}

// IsZero controls whether this element will be included in marshalled output.
func (t *Timeouts) IsZero() bool {
	return t == nil || *t == defaultTimeouts
}

func (t *Timeouts) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(t))
}

func (t *Timeouts) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type timeouts Timeouts
	wp := (*timeouts)(t)
	return json.UnmarshalDecode(in, &wp)
}

const (
	defaultLogLevelsCLI            = slog.LevelInfo
	defaultLogLevelsKubeAuthDaemon = slog.LevelInfo
	defaultLogLevelsUserDaemon     = slog.LevelInfo
	defaultLogLevelsRootDaemon     = slog.LevelInfo
)

var defaultLogLevels = LogLevels{ //nolint:gochecknoglobals // constant
	CLI:            defaultLogLevelsCLI,
	KubeAuthDaemon: defaultLogLevelsKubeAuthDaemon,
	UserDaemon:     defaultLogLevelsUserDaemon,
	RootDaemon:     defaultLogLevelsRootDaemon,
}

type LogLevels struct {
	CLI            slog.Level `json:"cli"`
	KubeAuthDaemon slog.Level `json:"kubeAuthDaemon"`
	UserDaemon     slog.Level `json:"userDaemon"`
	RootDaemon     slog.Level `json:"rootDaemon"`
}

func (ll *LogLevels) defaults() DefaultsAware {
	return &defaultLogLevels
}

// merge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (ll *LogLevels) merge(o *LogLevels) {
	mergeNonDefaults(ll, o)
}

// IsZero controls whether this element will be included in marshalled output.
func (ll *LogLevels) IsZero() bool {
	return ll == nil || *ll == defaultLogLevels
}

func (ll *LogLevels) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(ll))
}

func (ll *LogLevels) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type logLevels LogLevels
	wp := (*logLevels)(ll)
	return json.UnmarshalDecode(in, &wp)
}

// Usage controls anonymous usage reporting. Reporting is opt-out: enabled by
// default. Disabling it short-circuits report construction, so no information
// is buffered or sent. The collector address has no built-in default; an empty
// address means reports are produced but never sent (they age out of the FIFO).
type Usage struct {
	Enabled          bool   `json:"enabled"`
	CollectorAddress string `json:"collectorAddress"`
	Insecure         bool   `json:"insecure"`
}

var defaultUsage = Usage{ //nolint:gochecknoglobals // constant
	Enabled:          true,
	CollectorAddress: "usg.tada.se:443",
}

func (u *Usage) defaults() DefaultsAware {
	return &defaultUsage
}

func (u *Usage) merge(o *Usage) {
	mergeNonDefaults(u, o)
}

func (u *Usage) IsZero() bool {
	return u == nil || *u == defaultUsage
}

func (u *Usage) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(u))
}

func (u *Usage) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	type usage Usage
	wp := (*usage)(u)
	return json.UnmarshalDecode(in, &wp)
}

type Images struct {
	PrivateRegistry        string `json:"registry"`
	PrivateAgentImage      string `json:"agentImage"`
	PrivateClientImage     string `json:"clientImage"`
	PrivateWebhookRegistry string `json:"webhookRegistry"`
}

const (
	defaultImagesRegistry = "ghcr.io/telepresenceio"
)

var defaultImages = Images{ //nolint:gochecknoglobals // constant
	PrivateRegistry: defaultImagesRegistry,
}

func (img *Images) defaults() DefaultsAware {
	return &defaultImages
}

// merge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (img *Images) merge(o *Images) {
	mergeNonDefaults(img, o)
}

// IsZero controls whether this element will be included in marshalled output.
func (img *Images) IsZero() bool {
	return img == nil || *img == defaultImages
}

func (img *Images) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(img))
}

func (img *Images) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type images Images
	wp := (*images)(img)
	return json.UnmarshalDecode(in, &wp)
}

func (img *Images) Registry(c context.Context) string {
	if img.PrivateRegistry == defaultImagesRegistry {
		env := GetEnv(c)
		if env.Registry != "" {
			return env.Registry
		}
	}
	return img.PrivateRegistry
}

func (img *Images) WebhookRegistry(_ context.Context) string {
	return img.PrivateWebhookRegistry
}

func (img *Images) AgentImage(c context.Context) string {
	if img.PrivateAgentImage != "" {
		return img.PrivateAgentImage
	}
	return GetEnv(c).AgentImage
}

func (img *Images) ClientImage(c context.Context) string {
	if img.PrivateClientImage != "" {
		return img.PrivateClientImage
	}
	return GetEnv(c).ClientImage
}

type Grpc struct {
	// MaxReceiveSize is the maximum message size in bytes the client can receive in a gRPC call or stream message.
	// Overrides the gRPC default of 4MB.
	MaxReceiveSizeV resource.Quantity `json:"maxReceiveSize"`

	// DaemonPort is the port where the containerized daemon exposes its Connector service. It will be exposed to a
	// randomly selected port on the host that the Telepresence CLI will connect to. The daemonPort defaults to 4038.
	DaemonPort uint16 `json:"daemonPort"`

	// TeleroutePort is the port where the containerized daemon exposes its Teleroute service that the Teleroute
	// Docker Network plugin will connect to.
	TeleroutePort uint16 `json:"teleroutePort"`

	// SimulateDisconnect can be set to a duration to simulate a disconnect some time after connecting.
	// Intended for debugging purposes only.
	SimulateDisconnect time.Duration `json:"simulateDisconnect"`

	// PingInterval is the interval between "remain" pings that the client makes to the traffic-manager.
	PingInterval time.Duration `json:"pingInterval"`

	// WatchRetryInterval is the interval between retries that a watcher uses when the gRPC connection to the traffic-manager is lost.
	WatchRetryInterval time.Duration `json:"watchRetryInterval"`
}

var defaultGrpc = Grpc{ //nolint:gochecknoglobals // constant
	DaemonPort:         4038,
	TeleroutePort:      4039,
	PingInterval:       time.Minute,
	WatchRetryInterval: 10 * time.Second,
}

func (g *Grpc) defaults() DefaultsAware {
	return &defaultGrpc
}

// merge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (g *Grpc) merge(o *Grpc) {
	mergeNonDefaults(g, o)
}

// IsZero controls whether this element will be included in marshalled output.
func (g *Grpc) IsZero() bool {
	return g == nil || *g == defaultGrpc
}

func (g *Grpc) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(g))
}

func (g *Grpc) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type grpc Grpc
	wp := (*grpc)(g)
	return json.UnmarshalDecode(in, &wp)
}

func (g *Grpc) MaxReceiveSize() int64 {
	if !g.MaxReceiveSizeV.IsZero() {
		if mz, ok := g.MaxReceiveSizeV.AsInt64(); ok {
			return mz
		}
	}
	return 0
}

var defaultIntercept = Intercept{ //nolint:gochecknoglobals // constant
	LocalShortcut:         true,
	LocalShortcutIsGlobal: true,
	MountCompletionDelay:  300 * time.Millisecond,
}

type DockerImage struct {
	RegistryAPI string `json:"registryAPI"`
	Registry    string `json:"registry"`
	Namespace   string `json:"namespace"`
	Repository  string `json:"repository"`
	Tag         string `json:"tag"`
}

type Intercept struct {
	DefaultPort           int           `json:"defaultPort"`
	UseFtp                bool          `json:"useFtp"`
	LocalShortcut         bool          `json:"localShortcut"`
	LocalShortcutIsGlobal bool          `json:"localShortcutIsGlobal"`
	MountsRoot            string        `json:"mountsRoot"`
	MountCompletionDelay  time.Duration `json:"mountCompletionDelay"`
	SshfsPath             string        `json:"sshfsPath"`
}

func (ic *Intercept) defaults() DefaultsAware {
	return &defaultIntercept
}

// merge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (ic *Intercept) merge(o *Intercept) {
	mergeNonDefaults(ic, o)
}

// IsZero controls whether this element will be included in marshalled output.
func (ic *Intercept) IsZero() bool {
	return ic == nil || *ic == defaultIntercept
}

func (ic *Intercept) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(ic))
}

func (ic *Intercept) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type intercept Intercept
	wp := (*intercept)(ic)
	return json.UnmarshalDecode(in, &wp)
}

var defaultNodeAgent = NodeAgent{} //nolint:gochecknoglobals // constant

// NodeAgent controls the client-side default for node-hosted traffic-agent
// mode.
type NodeAgent struct {
	// Enabled makes telepresence intercept, wiretap, and ingest behave as if
	// --node-agent was given, unless the flag is passed explicitly.
	Enabled bool `json:"enabled"`
}

func (na *NodeAgent) defaults() DefaultsAware {
	return &defaultNodeAgent
}

// merge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (na *NodeAgent) merge(o *NodeAgent) {
	mergeNonDefaults(na, o)
}

// IsZero controls whether this element will be included in marshalled output.
func (na *NodeAgent) IsZero() bool {
	return na == nil || *na == defaultNodeAgent
}

func (na *NodeAgent) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(na))
}

func (na *NodeAgent) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type nodeAgent NodeAgent
	wp := (*nodeAgent)(na)
	return json.UnmarshalDecode(in, &wp)
}

type Cluster struct {
	DefaultManagerNamespace string   `json:"defaultManagerNamespace"`
	MappedNamespaces        []string `json:"mappedNamespaces"`
	ForceSPDY               bool     `json:"forceSPDY"`
	AgentPortForward        bool     `json:"agentPortForward"`

	// ManagerAddress, when set, is an external control-plane endpoint dialed
	// directly instead of through a Kubernetes port-forward, e.g.
	// tls://tm.example.com:8443. Empty means the classic port-forward
	// transport.
	ManagerAddress string `json:"managerAddress"`

	// ManagerServerCA pins the external ManagerAddress endpoint's server
	// certificate: a PEM block, a base64-encoded PEM block, or a path to a
	// file containing one. Empty means the system trust roots.
	ManagerServerCA string `json:"managerServerCA"`

	// deprecated, use Routing.VirtualSubnet
	OldVirtualIPSubnet string `json:"virtualIPSubnet"`
}

// UsesExternalManager reports whether the traffic-manager is dialed through an
// external endpoint instead of a Kubernetes port-forward, in which case the
// client makes no Kubernetes API calls at all.
func (cc *Cluster) UsesExternalManager() bool {
	return cc.ManagerAddress != ""
}

// This is used by a different config -- the k8s_config, which needs to be able to tell if it's overridden at a cluster or environment variable level.
// Hence, we don't default to "ambassador" but to empty, so that it can check that no default has been given.
const defaultDefaultManagerNamespace = ""

var defaultCluster = Cluster{ //nolint:gochecknoglobals // constant
	DefaultManagerNamespace: defaultDefaultManagerNamespace,
	AgentPortForward:        true,
}

func (cc *Cluster) defaults() DefaultsAware {
	return &defaultCluster
}

// merge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (cc *Cluster) merge(o *Cluster) {
	mergeNonDefaults(cc, o)
}

// IsZero controls whether this element will be included in marshalled output.
func (cc *Cluster) IsZero() bool {
	return cc == nil || isDefault(cc)
}

func (cc *Cluster) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(cc))
}

func (cc *Cluster) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type cluster Cluster
	wp := (*cluster)(cc)
	return json.UnmarshalDecode(in, &wp)
}

type Telemount DockerImage

var defaultTelemount = Telemount{ //nolint:gochecknoglobals // constant
	RegistryAPI: "ghcr.io/v2",
	Registry:    "ghcr.io",
	Namespace:   "telepresenceio",
	Repository:  "telemount",
	Tag:         "0.3.2",
}

func (tm *Telemount) defaults() DefaultsAware {
	return &defaultTelemount
}

func (tm *Telemount) IsZero() bool {
	return *tm == defaultTelemount
}

func (tm *Telemount) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(tm))
}

func (tm *Telemount) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type telemount Telemount
	wp := (*telemount)(tm)
	return json.UnmarshalDecode(in, &wp)
}

type Teleroute DockerImage

var defaultTeleroute = Teleroute{ //nolint:gochecknoglobals // constant
	RegistryAPI: "ghcr.io/v2",
	Registry:    "ghcr.io",
	Namespace:   "telepresenceio",
	Repository:  "teleroute",
	Tag:         "0.5.0",
}

func (tr *Teleroute) defaults() DefaultsAware {
	return &defaultTeleroute
}

func (tr *Teleroute) IsZero() bool {
	return *tr == defaultTeleroute
}

func (tr *Teleroute) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(tr))
}

func (tr *Teleroute) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type teleroute Teleroute
	wp := (*teleroute)(tr)
	return json.UnmarshalDecode(in, &wp)
}

type Docker struct {
	// If set, add flag "--add-host=host.docker.internal:host-gateway" when starting the containerized daemon container
	AddHostGateway bool      `json:"addHostGateway,omitzero"`
	Telemount      Telemount `json:"telemount,omitzero"`
	Teleroute      Teleroute `json:"teleroute,omitzero"`
	HostGateway    string    `json:"hostGateway,omitzero"`
	EnableIPv4     bool      `json:"enableIPv4,omitzero"`
	EnableIPv6     bool      `json:"enableIPv6,omitzero"`
}

const (
	DefaultHostGateway = "host.docker.internal"
	defaultEnableIPv4  = true
	defaultEnableIPv6  = true
)

var defaultDocker = Docker{ //nolint:gochecknoglobals // constant
	AddHostGateway: defaultAddHostGateway,
	Telemount:      defaultTelemount,
	Teleroute:      defaultTeleroute,
	HostGateway:    DefaultHostGateway,
	EnableIPv4:     defaultEnableIPv4,
	EnableIPv6:     defaultEnableIPv6,
}

func (d *Docker) defaults() DefaultsAware {
	return &defaultDocker
}

// merge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (d *Docker) merge(o *Docker) {
	mergeNonDefaults(d, o)
}

// IsZero controls whether this element will be included in marshaled output.
func (d *Docker) IsZero() bool {
	return d == nil || isDefault(d)
}

func (d *Docker) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(d))
}

func (d *Docker) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type docker Docker
	wp := (*docker)(d)
	return json.UnmarshalDecode(in, &wp)
}

type Helm struct {
	ChartURL string `json:"chartURL"`
}

const defaultChartURL = "oci://ghcr.io/telepresenceio/telepresence-oss"

var defaultHelm = Helm{ //nolint:gochecknoglobals // constant
	ChartURL: defaultChartURL,
}

func (d *Helm) defaults() DefaultsAware {
	return &defaultHelm
}

// merge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (d *Helm) merge(o *Helm) {
	mergeNonDefaults(d, o)
}

// IsZero controls whether this element will be included in marshaled output.
func (d *Helm) IsZero() bool {
	return d == nil || isDefault(d)
}

func (d *Helm) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(d))
}

func (d *Helm) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type helm Helm
	wp := (*helm)(d)
	return json.UnmarshalDecode(in, &wp)
}

type Routing struct {
	Subnets              []netip.Prefix `json:"subnets,omitempty"`
	AlsoProxy            []netip.Prefix `json:"alsoProxySubnets,omitempty"`
	NeverProxy           []netip.Prefix `json:"neverProxySubnets,omitempty"`
	AllowConflicting     []netip.Prefix `json:"allowConflictingSubnets,omitempty"`
	VirtualSubnet        netip.Prefix   `json:"virtualSubnet"`
	AutoResolveConflicts bool           `json:"autoResolveConflicts"`
	UseTAP               bool           `json:"useTAP"`

	// For backward compatibility.
	OldAlsoProxy        []netip.Prefix `json:"alsoProxy,omitempty"`
	OldNeverProxy       []netip.Prefix `json:"neverProxy,omitempty"`
	OldAllowConflicting []netip.Prefix `json:"allowConflicting,omitempty"`

	// Deprecated: no longer used. Use the route-controller DaemonSet instead.
	RecursionBlockDuration time.Duration `json:"recursionBlockDuration,omitempty"`
	// Deprecated: no longer used. Use the route-controller DaemonSet instead.
	RecursionBlockTreads int `json:"recursionBlockTreads,omitempty"`
}

const defaultAutoResolveConflicts = true

var defaultRouting = Routing{ //nolint:gochecknoglobals // constant
	VirtualSubnet:        defaultVirtualSubnet,
	AutoResolveConflicts: defaultAutoResolveConflicts,
}

func (r *Routing) defaults() DefaultsAware {
	return &defaultRouting
}

func (r *Routing) merge(o *Routing) {
	if len(o.AlsoProxy) > 0 {
		r.AlsoProxy = o.AlsoProxy
	} else if len(o.OldAlsoProxy) > 0 {
		r.AlsoProxy = o.OldAlsoProxy
	}
	if len(o.NeverProxy) > 0 {
		r.NeverProxy = o.NeverProxy
	} else if len(o.OldNeverProxy) > 0 {
		r.NeverProxy = o.OldNeverProxy
	}
	if len(o.AllowConflicting) > 0 {
		r.AllowConflicting = o.AllowConflicting
	} else if len(o.OldAllowConflicting) > 0 {
		r.AllowConflicting = o.OldAllowConflicting
	}
	if len(o.Subnets) > 0 {
		r.Subnets = o.Subnets
	}
	if o.VirtualSubnet != defaultVirtualSubnet {
		r.VirtualSubnet = o.VirtualSubnet
	}
	if o.AutoResolveConflicts != defaultAutoResolveConflicts { //nolint:staticcheck // keep for the semantic clarity
		r.AutoResolveConflicts = o.AutoResolveConflicts
	}
	if o.UseTAP {
		r.UseTAP = o.UseTAP
	}
}

// IsZero controls whether this element will be included in marshalled output.
func (r *Routing) IsZero() bool {
	return r == nil || isDefault(r)
}

func (r *Routing) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(r))
}

func (r *Routing) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type routing Routing
	wp := (*routing)(r)
	return json.UnmarshalDecode(in, &wp)
}

func (d *DNS) Equal(o *DNS) bool {
	if d == nil || o == nil {
		return d == o
	}
	return slices.Equal(o.LocalAddresses, d.LocalAddresses) &&
		o.VIFAddress == d.VIFAddress &&
		o.LookupTimeout == d.LookupTimeout &&
		o.RecursionCheck == d.RecursionCheck &&
		slices.Equal(o.IncludeSuffixes, d.IncludeSuffixes) &&
		slices.Equal(o.ExcludeSuffixes, d.ExcludeSuffixes) &&
		slices.Equal(o.Excludes, d.Excludes) &&
		slices.Equal(o.Mappings, d.Mappings)
}

var DefaultExcludeSuffixes = []string{ //nolint:gochecknoglobals // constant
	".com",
	".io",
	".net",
	".org",
	".ru",
}

var defaultDNS = DNS{ //nolint:gochecknoglobals // constant
	ExcludeSuffixes: DefaultExcludeSuffixes,
}

func (d *DNS) defaults() DefaultsAware {
	return &defaultDNS
}

// merge merges this instance with the non-zero values of the given argument. The argument values take priority.
func (d *DNS) merge(o *DNS) {
	mergeNonDefaults(d, o)
}

// IsZero controls whether this element will be included in marshalled output.
func (d *DNS) IsZero() bool {
	return d == nil || d.Equal(&defaultDNS)
}

func (d *DNS) MarshalJSONTo(out *jsontext.Encoder) error {
	return json.MarshalEncode(out, mapWithoutDefaults(d))
}

func (d *DNS) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	// Prevent that the original object is cleared when an empty object is decoded by passing the address
	// of the pointer to the object. The unmarshal will then instead clear the pointer (wp becomes nil) and
	// leave the underlying object intact. In other words, this code achieves "omitempty" during unmarshal.
	type dns DNS
	wp := (*dns)(d)
	err := json.UnmarshalDecode(in, &wp)
	if err == nil {
		if d.LocalIP.IsValid() && len(d.LocalAddresses) == 0 {
			d.LocalAddresses = []netip.AddrPort{netip.AddrPortFrom(d.LocalIP, 53)}
		}
		if d.LocalAddress.IsValid() && len(d.LocalAddresses) == 0 {
			d.LocalAddresses = []netip.AddrPort{d.LocalAddress}
		}
		if d.RemoteIP.IsValid() && !d.VIFAddress.IsValid() {
			d.VIFAddress = netip.AddrPortFrom(d.RemoteIP, 53)
		}
	}
	return err
}

type configKey struct{}

// WithConfig returns a context with the given Config.
func WithConfig(ctx context.Context, cfg Config) context.Context {
	cfgCopy := *cfg.Base()
	return context.WithValue(ctx, configKey{}, &cfgCopy)
}

func GetConfig(ctx context.Context) Config {
	if cfg, ok := ctx.Value(configKey{}).(*config); ok {
		return cfg
	}
	panic("no Config has been set")
}

// GetConfigNoDefault returns the Config carried by ctx, or nil when none has
// been stored. Unlike GetConfig it never panics.
func GetConfigNoDefault(ctx context.Context) Config {
	if cfg, ok := ctx.Value(configKey{}).(*config); ok {
		return cfg
	}
	return nil
}

// ReplaceConfig replaces the config last stored using WithConfig with the given Config.
// The function returns true if an existing config was replaced, false if no such config
// existed.
func ReplaceConfig(ctx context.Context, cfg Config) bool {
	if cfgImpl, ok := ctx.Value(configKey{}).(*config); ok {
		*cfgImpl = *cfg.Base()
		return true
	}
	return false
}

type configFileKey struct{}

// WithConfigFile sets the config file to use and overrides the default which is using "config.yml" from the AppUserConfigDir.
func WithConfigFile(ctx context.Context, configFile string) context.Context {
	return context.WithValue(ctx, configFileKey{}, configFile)
}

// GetConfigFile gets the path to the configFile.
func GetConfigFile(c context.Context) string {
	if configFile, ok := c.Value(configFileKey{}).(string); ok {
		return configFile
	}
	return filepath.Join(filelocation.AppUserConfigDir(c), ConfigFile)
}

// GetDefaultConfig returns the default configuration settings.
func GetDefaultConfig() Config {
	return getDefaultConfig()
}

var defaultConfig = config{ //nolint:gochecknoglobals // constant
	OSSpecificConfig: GetDefaultOSSpecificConfig(),
	TimeoutsV:        defaultTimeouts,
	LogLevelsV:       defaultLogLevels,
	ImagesV:          defaultImages,
	GrpcV:            defaultGrpc,
	InterceptV:       defaultIntercept,
	NodeAgentV:       defaultNodeAgent,
	ClusterV:         defaultCluster,
	DockerV:          defaultDocker,
	DNSV:             defaultDNS,
	RoutingV:         defaultRouting,
	HelmV:            defaultHelm,
	UsageV:           defaultUsage,
}

// getDefaultConfig returns the default configuration settings.
func getDefaultConfig() *config {
	c := new(config)
	*c = defaultConfig
	return c
}

// LoadConfig loads and returns the Telepresence configuration.
//
// Two files are consulted, in order:
//
//  1. The machine-wide config under filelocation.AppSystemConfigDir
//     (e.g. /etc/telepresence/config.yml on Linux). Written by the platform
//     installers to pre-seed defaults such as the usage-reporting opt-out.
//  2. The per-user config under filelocation.AppUserConfigDir, or whatever
//     was set via WithConfigFile.
//
// Both files are parsed with ParseConfigYAML and combined with
// DestructiveMerge: the user file overrides the system file on every key
// it sets to a non-default value. An administrator's non-default setting
// therefore wins over a user who hasn't explicitly chosen something
// different from the default — relevant e.g. for usage.enabled=false in
// the system file. If a file does not exist it is silently skipped; an
// unreadable or malformed file is a hard error.
func LoadConfig(c context.Context) (cfg Config, err error) {
	// Pinning via WithConfigFile (used by the rootd, which receives its
	// path on the command line) means: read exactly the named file.
	cfg = GetDefaultConfig()
	sysDir := filelocation.AppSystemConfigDir(c)
	if file, pinned := c.Value(configFileKey{}).(string); pinned {
		// The installed system config is trusted only when the administrator owns it, however it is named.
		if file == filepath.Join(filelocation.RootConfigDir, ConfigFile) {
			err = mergeSystemConfigFile(c, cfg, filelocation.RootConfigDir)
		} else {
			err = mergeConfigFile(c, cfg, file)
		}
	} else {
		if err := mergeSystemConfigFile(c, cfg, sysDir); err != nil {
			return nil, err
		}
		err = mergeConfigFile(c, cfg, GetConfigFile(c))
	}
	if err != nil {
		return cfg, err
	}
	// The opt-out marker file is the canonical machine-wide kill switch for
	// usage reporting. Installers (and admins) manage it as an empty file
	// rather than rewriting YAML, so the YAML stays untouched by installer
	// upgrades. The marker overrides whatever the config files said.
	if _, statErr := os.Stat(filepath.Join(sysDir, UsageOptOutFile)); statErr == nil {
		cfg.Usage().Enabled = false
	}
	return cfg, nil
}

// mergeSystemConfigFile merges the machine-wide config file in sysDir. The installed location is used only when
// the file and its directories belong to the administrator. A directory set by the context is the caller's choice.
func mergeSystemConfigFile(c context.Context, cfg Config, sysDir string) error {
	fileName := filepath.Join(sysDir, ConfigFile)
	if sysDir == filelocation.RootConfigDir {
		if err := filelocation.TrustedManagedFile(c, fileName, sysDir); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return errcat.Config.New(err)
		}
	}
	return mergeConfigFile(c, cfg, fileName)
}

// mergeConfigFile reads fileName, parses it as YAML, and DestructiveMerges
// it onto cfg. A missing file is a no-op; any other I/O or parse error is
// returned wrapped as an errcat.Config error.
func mergeConfigFile(c context.Context, cfg Config, fileName string) error {
	bs, err := os.ReadFile(fileName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return errcat.Config.New(err)
	}
	parsed, err := ParseConfigYAML(c, fileName, bs)
	if err != nil {
		return errcat.Config.New(err)
	}
	cfg.DestructiveMerge(parsed)
	return nil
}

// RoutingSnake is the same as Routing but with snake_case json/yaml names.
type RoutingSnake struct {
	Subnets              []netip.Prefix `json:"subnets"`
	AlsoProxy            []netip.Prefix `json:"also_proxy_subnets"`
	NeverProxy           []netip.Prefix `json:"never_proxy_subnets"`
	AllowConflicting     []netip.Prefix `json:"allow_conflicting_subnets"`
	VirtualSubnet        netip.Prefix   `json:"virtual_subnet"`
	AutoResolveConflicts bool           `json:"auto_resolve_conflicts"`
	UseTAP               bool           `json:"use_tap"`
}

// DNSMapping contains a hostname and its associated alias. When requesting the name, the intended behavior is
// to resolve the alias instead.
type DNSMapping struct {
	Name     string `json:"name,omitempty" yaml:"name,omitempty"`
	AliasFor string `json:"aliasFor,omitempty" yaml:"aliasFor,omitempty"`
}

type DNSMappings []*DNSMapping

func (d *DNSMappings) FromRPC(rpcMappings []*daemon.DNSMapping) {
	*d = make(DNSMappings, 0, len(rpcMappings))
	for i := range rpcMappings {
		*d = append(*d, &DNSMapping{
			Name:     rpcMappings[i].Name,
			AliasFor: rpcMappings[i].AliasFor,
		})
	}
}

func (d DNSMappings) ToRPC() []*daemon.DNSMapping {
	rpcMappings := make([]*daemon.DNSMapping, 0, len(d))
	for i := range d {
		rpcMappings = append(rpcMappings, &daemon.DNSMapping{
			Name:     d[i].Name,
			AliasFor: d[i].AliasFor,
		})
	}
	return rpcMappings
}

type DNS struct {
	Error string `json:"error"`

	// LocalIP
	//
	// Deprecated: Use LocalAddresses.
	LocalIP netip.Addr `json:"localIP"`

	// RemoteIP
	//
	// Deprecated: Use VIFAddress.
	RemoteIP netip.Addr `json:"remoteIP"`

	// Deprecated: Use LocalAddresses.
	LocalAddress netip.AddrPort `json:"localAddress"`

	LocalAddresses  []netip.AddrPort `json:"localAddresses"`
	VIFAddress      netip.AddrPort   `json:"vifAddress"`
	IncludeSuffixes []string         `json:"includeSuffixes"`
	ExcludeSuffixes []string         `json:"excludeSuffixes"`
	Excludes        []string         `json:"excludes"`
	Mappings        DNSMappings      `json:"mappings"`
	LookupTimeout   time.Duration    `json:"lookupTimeout"`
	// RecursionCheck makes the client tell the cluster's resolver to resolve a name that belongs to
	// the cluster only inside the cluster domain, so that the cluster's DNS never forwards it to its
	// upstream server.
	RecursionCheck   bool `json:"recursionCheck"`
	UseComplexLookup bool `json:"useComplexLookup"`
}

// DNSSnake is the same as DNS but with snake_case json/yaml names.
type DNSSnake struct {
	Error            string           `json:"error"`
	LocalAddresses   []netip.AddrPort `json:"local_addresses"`
	VIFAddress       netip.AddrPort   `json:"vif_address"`
	IncludeSuffixes  []string         `json:"include_suffixes"`
	ExcludeSuffixes  []string         `json:"exclude_suffixes"`
	Excludes         []string         `json:"excludes"`
	Mappings         DNSMappings      `json:"mappings"`
	LookupTimeout    time.Duration    `json:"lookup_timeout"`
	RecursionCheck   bool             `json:"recursion_check"`
	UseComplexLookup bool             `json:"use_complex_lookup"`
}

func (d *DNS) ToRPC() *daemon.DNSConfig {
	rd := daemon.DNSConfig{
		ExcludeSuffixes: d.ExcludeSuffixes,
		IncludeSuffixes: d.IncludeSuffixes,
		Excludes:        d.Excludes,
		LookupTimeout:   durationpb.New(d.LookupTimeout),
		RecursionCheck:  d.RecursionCheck,
		Error:           d.Error,
	}
	for _, a := range d.LocalAddresses {
		aBin, _ := a.MarshalBinary()
		rd.LocalAddresses = append(rd.LocalAddresses, aBin)
	}
	if d.VIFAddress.IsValid() {
		rd.VifAddress, _ = d.VIFAddress.MarshalBinary()
	}
	if len(d.Mappings) > 0 {
		rd.Mappings = make([]*daemon.DNSMapping, len(d.Mappings))
		for i, n := range d.Mappings {
			rd.Mappings[i] = &daemon.DNSMapping{
				Name:     n.Name,
				AliasFor: n.AliasFor,
			}
		}
	}
	return &rd
}

func (d *DNS) ToSnake() *DNSSnake {
	return &DNSSnake{
		LocalAddresses:   d.LocalAddresses,
		VIFAddress:       d.VIFAddress,
		ExcludeSuffixes:  d.ExcludeSuffixes,
		IncludeSuffixes:  d.IncludeSuffixes,
		Excludes:         d.Excludes,
		Mappings:         d.Mappings,
		LookupTimeout:    d.LookupTimeout,
		RecursionCheck:   d.RecursionCheck,
		UseComplexLookup: d.UseComplexLookup,
		Error:            d.Error,
	}
}

func MappingsFromRPC(mappings []*daemon.DNSMapping) DNSMappings {
	if l := len(mappings); l > 0 {
		ml := make(DNSMappings, l)
		for i, m := range mappings {
			ml[i] = &DNSMapping{
				Name:     m.Name,
				AliasFor: m.AliasFor,
			}
		}
		return ml
	}
	return nil
}

func (r *Routing) ToSnake() *RoutingSnake {
	return &RoutingSnake{
		Subnets:              r.Subnets,
		AlsoProxy:            r.AlsoProxy,
		NeverProxy:           r.NeverProxy,
		AllowConflicting:     r.AllowConflicting,
		AutoResolveConflicts: r.AutoResolveConflicts,
		VirtualSubnet:        r.VirtualSubnet,
		UseTAP:               r.UseTAP,
	}
}

type SessionConfig struct {
	Config       `json:"clientConfig"`
	ClientFile   string `json:"clientFile"`
	LogDirectory string `json:"logDirectory"`
}

func (sc *SessionConfig) UnmarshalJSON(data []byte) error {
	type tmpType SessionConfig
	var tmpJSON tmpType
	tmpJSON.Config = GetDefaultConfig()
	if err := json2.Unmarshal(data, &tmpJSON, false); err != nil {
		return err
	}
	*sc = SessionConfig(tmpJSON)
	return nil
}
