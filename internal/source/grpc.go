package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/obleey/omegacd/internal/blob"
	"github.com/obleey/omegacd/internal/domain"
	sourcev1 "github.com/obleey/omegacd/internal/proto/source/v1"
)

// Serve registers s as the source/v1 service on g; log gets the requests that fail.
func Serve(g *grpc.Server, s domain.Source, log *slog.Logger) {
	sourcev1.RegisterSourceServiceServer(g, &grpcServer{s: s, log: log})
}

type grpcServer struct {
	sourcev1.UnimplementedSourceServiceServer
	s   domain.Source
	log *slog.Logger
}

// toStatus keeps the domain errors callers test for across the wire, and logs err (Q136): at Warn what the Control
// Plane didn't cause (Git, the disk), at debug what it reports itself.
func (g *grpcServer) toStatus(ctx context.Context, err error) error {
	code := codes.Unknown
	switch {
	case err == nil:
		return nil
	case errors.Is(err, domain.ErrNotFound):
		code = codes.NotFound
	case errors.Is(err, domain.ErrInvalid):
		code = codes.InvalidArgument
	case errors.Is(err, domain.ErrAlreadyExists):
		code = codes.AlreadyExists
	}
	call, _ := grpc.Method(ctx)
	if code == codes.Unknown {
		g.log.WarnContext(ctx, "source server request failed", "call", call, "err", err)
	} else {
		g.log.DebugContext(ctx, "source server request refused", "call", call, "err", err)
	}
	return status.Error(code, err.Error())
}

func (g *grpcServer) Resolve(ctx context.Context, r *sourcev1.ResolveRequest) (*sourcev1.ResolveResponse, error) {
	rev, err := g.s.Resolve(ctx, r.RepoUrl, r.Ref)
	return &sourcev1.ResolveResponse{Revision: rev}, g.toStatus(ctx, err)
}

func (g *grpcServer) Invalidate(_ context.Context, r *sourcev1.InvalidateRequest) (*sourcev1.InvalidateResponse, error) {
	g.s.Invalidate(r.RepoUrl)
	return &sourcev1.InvalidateResponse{}, nil
}

func (g *grpcServer) Render(ctx context.Context, r *sourcev1.RenderRequest) (*sourcev1.RenderResponse, error) {
	out, err := g.s.Render(ctx, domain.RenderSpec{RepoURL: r.RepoUrl, Revision: r.Revision, Path: r.Path,
		ComposeFiles: r.ComposeFiles, Profiles: r.Profiles, Apps: r.Apps, Recipients: r.Recipients})
	if err != nil {
		return nil, g.toStatus(ctx, err)
	}
	resp := &sourcev1.RenderResponse{Checksum: out.Checksum, Warnings: out.Warnings}
	if out.Invalid != nil {
		resp.Invalid = out.Invalid.Error()
	}
	for _, f := range out.Files {
		resp.Files = append(resp.Files, &sourcev1.File{Path: f.Path, Mode: uint32(f.Mode), Sha256: f.SHA256})
	}
	for _, a := range out.Apps {
		resp.Apps = append(resp.Apps, &sourcev1.AppDefinition{Name: a.Name, Kind: a.Kind, RepoUrl: a.RepoURL, Path: a.Path,
			TargetRevision: a.TargetRevision, ComposeFiles: a.ComposeFiles, Profiles: a.Profiles, Host: a.Host,
			AutoSync: a.AutoSync, SelfHeal: a.SelfHeal, Prune: a.Prune, PruneVolumes: a.PruneVolumes, Adopt: a.Adopt})
	}
	return resp, nil
}

const chunkSize = 1 << 20

func (g *grpcServer) Blob(r *sourcev1.BlobRequest, stream grpc.ServerStreamingServer[sourcev1.BlobResponse]) error {
	ctx := stream.Context()
	b, err := g.s.Blob(ctx, r.Sha256)
	if err != nil {
		return g.toStatus(ctx, err)
	}
	for len(b) > 0 {
		n := min(chunkSize, len(b))
		if err := stream.Send(&sourcev1.BlobResponse{Data: b[:n]}); err != nil {
			g.log.DebugContext(ctx, "blob not sent: the Control Plane went away", "sha256", r.Sha256, "err", err)
			return err
		}
		b = b[n:]
	}
	return nil
}

func (g *grpcServer) Diff(ctx context.Context, r *sourcev1.DiffRequest) (*sourcev1.DiffResponse, error) {
	d, err := g.s.Diff(ctx, r.RepoUrl, r.FromRevision, r.ToRevision, r.Path)
	return &sourcev1.DiffResponse{Diff: d}, g.toStatus(ctx, err)
}

func (g *grpcServer) CheckAccess(ctx context.Context, r *sourcev1.CheckAccessRequest) (*sourcev1.CheckAccessResponse, error) {
	a, err := g.s.CheckAccess(ctx, r.RepoUrl)
	return &sourcev1.CheckAccessResponse{Access: a.Access, CredentialPrefix: a.CredentialPrefix,
		DefaultBranch: a.DefaultBranch, Message: a.Message}, g.toStatus(ctx, err)
}

func (g *grpcServer) ListCredentials(ctx context.Context, _ *sourcev1.ListCredentialsRequest) (*sourcev1.ListCredentialsResponse, error) {
	cs, err := g.s.ListCredentials(ctx)
	resp := &sourcev1.ListCredentialsResponse{}
	for _, c := range cs {
		resp.Credentials = append(resp.Credentials, toCredential(c))
	}
	return resp, g.toStatus(ctx, err)
}

func (g *grpcServer) PutCredential(ctx context.Context, r *sourcev1.PutCredentialRequest) (*sourcev1.PutCredentialResponse, error) {
	c := r.GetCredential()
	saved, err := g.s.SaveCredential(ctx, domain.RepoCredential{ID: c.GetId(), URLPrefix: c.GetUrlPrefix(),
		Username: c.GetUsername(), Password: c.GetPassword(), SSHPrivateKey: c.GetSshPrivateKey()})
	if err != nil {
		return nil, g.toStatus(ctx, err)
	}
	return &sourcev1.PutCredentialResponse{Credential: toCredential(saved)}, nil
}

func (g *grpcServer) DeleteCredential(ctx context.Context, r *sourcev1.DeleteCredentialRequest) (*sourcev1.DeleteCredentialResponse, error) {
	return &sourcev1.DeleteCredentialResponse{}, g.toStatus(ctx, g.s.DeleteCredential(ctx, r.Id))
}

// toCredential never carries secrets: they only go to the Source Server.
func (g *grpcServer) Status(ctx context.Context, _ *sourcev1.StatusRequest) (*sourcev1.StatusResponse, error) {
	st, err := g.s.Status(ctx)
	return &sourcev1.StatusResponse{Version: st.Version, Repositories: st.Repositories, RepoCacheBytes: st.RepoCacheBytes,
		BlobCacheBytes: st.BlobCacheBytes}, g.toStatus(ctx, err)
}

func toCredential(c domain.RepoCredential) *sourcev1.Credential {
	return &sourcev1.Credential{Id: c.ID, UrlPrefix: c.URLPrefix, Username: c.Username, HasPassword: c.HasPassword, HasSshKey: c.HasSSHKey}
}

func fromCredential(c *sourcev1.Credential) domain.RepoCredential {
	return domain.RepoCredential{ID: c.Id, URLPrefix: c.UrlPrefix, Username: c.Username, HasPassword: c.HasPassword, HasSSHKey: c.HasSshKey}
}

// Client is a standalone Source Server, over gRPC with mTLS.
type Client struct {
	conn *grpc.ClientConn
	c    sourcev1.SourceServiceClient
	log  *slog.Logger
	url  string      // OMEGACD_SOURCE_SERVER, as configured
	down atomic.Bool // the last call found it unreachable
	// OnBack is called (in a goroutine) when the Source Server answers again after it was unreachable (Q381)
	OnBack func()
	// probeEvery is how often an unreachable Source Server is asked for its Status, so OnBack comes within seconds of
	// it answering, not at the next poll or webhook (M7-04 finding 72, Q471)
	probeEvery time.Duration
	closed     atomic.Bool
}

var _ domain.Source = (*Client)(nil)

// Dial connects to the Source Server at rawURL (https://host:port) with the client certificate in tlsDir.
func Dial(rawURL, tlsDir string, log *slog.Logger) (*Client, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Port() == "" {
		return nil, fmt.Errorf("OMEGACD_SOURCE_SERVER=%q: want https://host:port", rawURL)
	}
	cfg, err := ClientTLS(tlsDir, u.Hostname())
	if err != nil {
		return nil, err
	}
	// a restarted Source Server is found within seconds, not after gRPC's default backoff of up to two minutes (Q124)
	conn, err := grpc.NewClient(u.Host, grpc.WithTransportCredentials(credentials.NewTLS(cfg)),
		grpc.WithChainUnaryInterceptor(sendTrail), grpc.WithChainStreamInterceptor(sendTrailStream),
		grpc.WithConnectParams(grpc.ConnectParams{Backoff: backoff.Config{BaseDelay: time.Second, Multiplier: 1.6,
			Jitter: 0.2, MaxDelay: 5 * time.Second}, MinConnectTimeout: 5 * time.Second}))
	if err != nil { // coverage: unreachable, grpc.NewClient fails only on bad options, and these are fixed
		return nil, err
	}
	return &Client{conn: conn, c: sourcev1.NewSourceServiceClient(conn), log: log, url: rawURL, probeEvery: 5 * time.Second}, nil
}

func (c *Client) Close() error {
	c.closed.Store(true) // the probe ends
	return c.conn.Close()
}

// probe asks the unreachable Source Server for its Status until it answers (fromStatus then calls OnBack) or the
// client is closed (M7-04 finding 72).
func (c *Client) probe() {
	for c.down.Load() && !c.closed.Load() {
		time.Sleep(c.probeEvery)
		ctx, cancel := context.WithTimeout(context.Background(), c.probeEvery)
		_, err := c.c.Status(ctx, &sourcev1.StatusRequest{})
		cancel()
		c.fromStatus(err) // only whether it answered matters: fromStatus logs it and calls OnBack
	}
}

// remoteErr is an error from the Source Server, still matching ErrNotFound, ErrInvalid or ErrAlreadyExists.
type remoteErr struct {
	msg string
	is  error
}

func (e remoteErr) Error() string { return e.msg }
func (e remoteErr) Unwrap() error { return e.is }

func fromStatus(err error) error {
	st, ok := status.FromError(err)
	switch {
	case err == nil:
		return nil
	case !ok: // coverage: unreachable, a gRPC client returns only status errors
		return err
	case st.Code() == codes.NotFound:
		return remoteErr{st.Message(), domain.ErrNotFound}
	case st.Code() == codes.InvalidArgument:
		return remoteErr{st.Message(), domain.ErrInvalid}
	case st.Code() == codes.AlreadyExists:
		return remoteErr{st.Message(), domain.ErrAlreadyExists}
	}
	return fmt.Errorf("source server: %s", st.Message())
}

// fromStatus is err as fromStatus says it, an unreachable Source Server named by its configured address first, with
// gRPC's words after (Q379). It logs once when the Source Server becomes unreachable, and once when it answers again.
func (c *Client) fromStatus(err error) error {
	code := status.Code(err)
	if code == codes.Unavailable {
		if c.down.CompareAndSwap(false, true) {
			c.log.Warn("source server unreachable: Applications show Unknown, what is deployed keeps running", "url", c.url, "err", err)
			go c.probe()
		}
		return remoteErr{fmt.Sprintf("Source Server %s unreachable (OMEGACD_SOURCE_SERVER): %s", c.url, status.Convert(err).Message()),
			domain.ErrUnavailable}
	}
	if code != codes.Canceled && code != codes.DeadlineExceeded && c.down.CompareAndSwap(true, false) { // it answered
		c.log.Info("source server answers again", "url", c.url)
		if c.OnBack != nil {
			go c.OnBack()
		}
	}
	return fromStatus(err)
}

func (c *Client) Resolve(ctx context.Context, repoURL, rev string) (string, error) {
	r, err := c.c.Resolve(ctx, &sourcev1.ResolveRequest{RepoUrl: repoURL, Ref: rev})
	return r.GetRevision(), c.fromStatus(err)
}

// Invalidate is fire and forget, like the in-process one: the next Resolve fetches, or fails and says why (Q137).
func (c *Client) Invalidate(repoURL string) {
	if _, err := c.c.Invalidate(context.Background(), &sourcev1.InvalidateRequest{RepoUrl: repoURL}); err != nil {
		c.log.Debug("not invalidated on the Source Server: the next Resolve may use a fetch up to its cooldown old",
			"repo", redact(repoURL), "err", c.fromStatus(err))
	}
}

func (c *Client) Render(ctx context.Context, spec domain.RenderSpec) (domain.Rendered, error) {
	r, err := c.c.Render(ctx, &sourcev1.RenderRequest{RepoUrl: spec.RepoURL, Revision: spec.Revision, Path: spec.Path,
		ComposeFiles: spec.ComposeFiles, Profiles: spec.Profiles, Apps: spec.Apps, Recipients: spec.Recipients})
	if err != nil {
		return domain.Rendered{}, c.fromStatus(err)
	}
	out := domain.Rendered{Checksum: r.Checksum, Warnings: r.Warnings}
	if r.Invalid != "" {
		out.Invalid = remoteErr{r.Invalid, domain.ErrInvalid}
	}
	for _, f := range r.Files {
		out.Files = append(out.Files, domain.File{Path: f.Path, Mode: fs.FileMode(f.Mode), SHA256: f.Sha256})
	}
	for _, a := range r.Apps {
		out.Apps = append(out.Apps, domain.Application{Name: a.Name, Kind: a.Kind, RepoURL: a.RepoUrl, Path: a.Path,
			TargetRevision: a.TargetRevision, ComposeFiles: a.ComposeFiles, Profiles: a.Profiles, Host: a.Host,
			AutoSync: a.AutoSync, SelfHeal: a.SelfHeal, Prune: a.Prune, PruneVolumes: a.PruneVolumes, Adopt: a.Adopt})
	}
	return out, nil
}

func (c *Client) Blob(ctx context.Context, hash string) ([]byte, error) {
	stream, err := c.c.Blob(ctx, &sourcev1.BlobRequest{Sha256: hash})
	if err != nil {
		return nil, c.fromStatus(err)
	}
	var b bytes.Buffer
	for {
		r, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, c.fromStatus(err)
		}
		b.Write(r.Data)
	}
	if blob.Hash(b.Bytes()) != hash {
		return nil, fmt.Errorf("blob %s from the source server: content does not match", hash)
	}
	return b.Bytes(), nil
}

func (c *Client) Diff(ctx context.Context, repoURL, fromSHA, toSHA, path string) (string, error) {
	r, err := c.c.Diff(ctx, &sourcev1.DiffRequest{RepoUrl: repoURL, FromRevision: fromSHA, ToRevision: toSHA, Path: path})
	return r.GetDiff(), c.fromStatus(err)
}

func (c *Client) CheckAccess(ctx context.Context, repoURL string) (domain.RepoAccess, error) {
	r, err := c.c.CheckAccess(ctx, &sourcev1.CheckAccessRequest{RepoUrl: repoURL})
	if err != nil {
		return domain.RepoAccess{}, c.fromStatus(err)
	}
	return domain.RepoAccess{Access: r.Access, CredentialPrefix: r.CredentialPrefix, DefaultBranch: r.DefaultBranch, Message: r.Message}, nil
}

// Status asks the Source Server about itself (Q156); one older than the RPC answers "unimplemented": its version
// is then unknown, not an error.
func (c *Client) Status(ctx context.Context) (domain.SourceStatus, error) {
	r, err := c.c.Status(ctx, &sourcev1.StatusRequest{})
	if status.Code(err) == codes.Unimplemented {
		c.log.DebugContext(ctx, "the source server is older than its status: version unknown")
		return domain.SourceStatus{}, nil
	}
	if err != nil {
		return domain.SourceStatus{}, c.fromStatus(err)
	}
	return domain.SourceStatus{Version: r.Version, Repositories: r.Repositories, RepoCacheBytes: r.RepoCacheBytes,
		BlobCacheBytes: r.BlobCacheBytes}, nil
}

func (c *Client) ListCredentials(ctx context.Context) ([]domain.RepoCredential, error) {
	r, err := c.c.ListCredentials(ctx, &sourcev1.ListCredentialsRequest{})
	if err != nil {
		return nil, c.fromStatus(err)
	}
	out := []domain.RepoCredential{}
	for _, cr := range r.Credentials {
		out = append(out, fromCredential(cr))
	}
	return out, nil
}

func (c *Client) SaveCredential(ctx context.Context, cred domain.RepoCredential) (domain.RepoCredential, error) {
	r, err := c.c.PutCredential(ctx, &sourcev1.PutCredentialRequest{Credential: &sourcev1.Credential{Id: cred.ID,
		UrlPrefix: cred.URLPrefix, Username: cred.Username, Password: cred.Password, SshPrivateKey: cred.SSHPrivateKey}})
	if err != nil {
		return domain.RepoCredential{}, c.fromStatus(err)
	}
	return fromCredential(r.Credential), nil
}

func (c *Client) DeleteCredential(ctx context.Context, id int64) error {
	_, err := c.c.DeleteCredential(ctx, &sourcev1.DeleteCredentialRequest{Id: id})
	return c.fromStatus(err)
}
