package pluginv2

import (
	"context"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Client invokes a running yijie.plugin.v2 plugin over UDS (or loopback TCP) gRPC using the JSON codec.
type Client struct {
	conn *grpc.ClientConn
}

// DefaultRPCTimeouts bounds every plugin RPC by method suffix (R-M15). A hung
// plugin process must fail the call instead of wedging kernel jobs, sync
// loops, or delivery permanently. A caller-supplied earlier deadline always
// wins; callers may only shorten these defaults.
var DefaultRPCTimeouts = map[string]time.Duration{
	"Handshake":         10 * time.Second,
	"Health":            10 * time.Second,
	"QRAuthStart":       15 * time.Second,
	"QRAuthPoll":        15 * time.Second,
	"SearchCatalog":     60 * time.Second,
	"GetWorkDetail":     60 * time.Second,
	"ListFeed":          60 * time.Second,
	"ListDir":           30 * time.Second,
	"WatchChanges":      60 * time.Second,
	"ResolveStream":     30 * time.Second,
	"ResolveCandidates": 90 * time.Second,
	"SubmitTransfer":    60 * time.Second,
	"GetTransferStatus": 30 * time.Second,
	"CancelTransfer":    30 * time.Second,
}

// DefaultRPCTimeout returns the default timeout for a fully-qualified gRPC
// method path (e.g. "/yijie.plugin.v2.StoragePlugin/ListDir").
func DefaultRPCTimeout(method string) time.Duration {
	if idx := strings.LastIndexByte(method, '/'); idx >= 0 {
		method = method[idx+1:]
	}
	if d, ok := DefaultRPCTimeouts[method]; ok {
		return d
	}
	return 30 * time.Second
}

// invoke applies the per-RPC default timeout and merges it with any
// caller-provided deadline: the effective limit is the earlier of the two,
// so no call can exceed its type default (R-M15).
func (c *Client) invoke(ctx context.Context, method string, req, out any) error {
	def := DefaultRPCTimeout(method)
	if dl, ok := ctx.Deadline(); ok {
		if remaining := time.Until(dl); remaining <= 0 || remaining < def {
			// Caller deadline is already tighter (or expired): use ctx as-is.
			return c.conn.Invoke(ctx, method, req, out, grpc.CallContentSubtype("json"))
		}
	}
	tctx, cancel := context.WithTimeout(ctx, def)
	defer cancel()
	return c.conn.Invoke(tctx, method, req, out, grpc.CallContentSubtype("json"))
}

// Dial connects to a yijie.plugin.v2 plugin target (e.g. "unix:///path/to/plugin.sock" or "/path/to/plugin.sock").
func Dial(target string, extraOpts ...grpc.DialOption) (*Client, error) {
	t := strings.TrimSpace(target)
	if strings.HasPrefix(t, "/") {
		t = "unix://" + t
	}
	opts := []grpc.DialOption{
		grpc.WithDefaultCallOptions(grpc.CallContentSubtype("json")),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}
	opts = append(opts, extraOpts...)
	conn, err := grpc.NewClient(t, opts...)
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn}, nil
}

// Close closes the underlying gRPC connection.
func (c *Client) Close() error {
	if c != nil && c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// -----------------------------------------------------------------------------
// PluginCore
// -----------------------------------------------------------------------------

func (c *Client) Handshake(ctx context.Context, req HandshakeRequest) (*HandshakeResponse, error) {
	out := new(HandshakeResponse)
	err := c.invoke(ctx, "/"+CoreServiceName+"/Handshake", &req, out)
	return out, err
}

func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	out := new(HealthResponse)
	err := c.invoke(ctx, "/"+CoreServiceName+"/Health", &HealthRequest{}, out)
	return out, err
}

func (c *Client) QRAuthStart(ctx context.Context, req QRAuthStartRequest) (*QRAuthStartResponse, error) {
	out := new(QRAuthStartResponse)
	err := c.invoke(ctx, "/"+CoreServiceName+"/QRAuthStart", &req, out)
	return out, err
}

func (c *Client) QRAuthPoll(ctx context.Context, req QRAuthPollRequest) (*QRAuthPollResponse, error) {
	out := new(QRAuthPollResponse)
	err := c.invoke(ctx, "/"+CoreServiceName+"/QRAuthPoll", &req, out)
	return out, err
}

// -----------------------------------------------------------------------------
// CatalogPlugin
// -----------------------------------------------------------------------------

func (c *Client) SearchCatalog(ctx context.Context, req SearchCatalogRequest) (*SearchCatalogResponse, error) {
	out := new(SearchCatalogResponse)
	err := c.invoke(ctx, "/"+CatalogServiceName+"/SearchCatalog", &req, out)
	return out, err
}

func (c *Client) GetWorkDetail(ctx context.Context, req GetWorkDetailRequest) (*GetWorkDetailResponse, error) {
	out := new(GetWorkDetailResponse)
	err := c.invoke(ctx, "/"+CatalogServiceName+"/GetWorkDetail", &req, out)
	return out, err
}

func (c *Client) ListFeed(ctx context.Context, req ListFeedRequest) (*ListFeedResponse, error) {
	out := new(ListFeedResponse)
	err := c.invoke(ctx, "/"+CatalogServiceName+"/ListFeed", &req, out)
	return out, err
}

// -----------------------------------------------------------------------------
// StoragePlugin
// -----------------------------------------------------------------------------

func (c *Client) ListDir(ctx context.Context, req ListDirRequest) (*ListDirResponse, error) {
	out := new(ListDirResponse)
	err := c.invoke(ctx, "/"+StorageServiceName+"/ListDir", &req, out)
	return out, err
}

func (c *Client) WatchChanges(ctx context.Context, req WatchChangesRequest) (*WatchChangesResponse, error) {
	out := new(WatchChangesResponse)
	err := c.invoke(ctx, "/"+StorageServiceName+"/WatchChanges", &req, out)
	return out, err
}

func (c *Client) ResolveStream(ctx context.Context, req ResolveStreamRequest) (*ResolveStreamResponse, error) {
	out := new(ResolveStreamResponse)
	err := c.invoke(ctx, "/"+StorageServiceName+"/ResolveStream", &req, out)
	return out, err
}

// -----------------------------------------------------------------------------
// ResolverPlugin
// -----------------------------------------------------------------------------

func (c *Client) ResolveCandidates(ctx context.Context, req ResolveCandidatesRequest) (*ResolveCandidatesResponse, error) {
	out := new(ResolveCandidatesResponse)
	err := c.invoke(ctx, "/"+ResolverServiceName+"/ResolveCandidates", &req, out)
	return out, err
}

// -----------------------------------------------------------------------------
// TransferPlugin
// -----------------------------------------------------------------------------

func (c *Client) SubmitTransfer(ctx context.Context, req SubmitTransferRequest) (*SubmitTransferResponse, error) {
	out := new(SubmitTransferResponse)
	err := c.invoke(ctx, "/"+TransferServiceName+"/SubmitTransfer", &req, out)
	return out, err
}

func (c *Client) GetTransferStatus(ctx context.Context, req GetTransferStatusRequest) (*GetTransferStatusResponse, error) {
	out := new(GetTransferStatusResponse)
	err := c.invoke(ctx, "/"+TransferServiceName+"/GetTransferStatus", &req, out)
	return out, err
}

func (c *Client) CancelTransfer(ctx context.Context, req CancelTransferRequest) (*CancelTransferResponse, error) {
	out := new(CancelTransferResponse)
	err := c.invoke(ctx, "/"+TransferServiceName+"/CancelTransfer", &req, out)
	return out, err
}
