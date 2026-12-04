package vcs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sirupsen/logrus"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/transportsecurity"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs/vcsstarcsil"
	api "github.com/catalystcommunity/vcsstar/clients/go"
)

// VCSStar is the VCSStar provider (github.com/catalystcommunity/vcsstar).
// Reactorcide speaks CSIL-RPC to it with the API token of a VCSStar service
// account, and receives its signed HTTPS webhooks (docs/vcsstar.md).
const VCSStar Provider = "vcsstar"

// VCSStar webhook headers.
const (
	VCSStarEventHeader     = "X-Vcsstar-Event"
	VCSStarDeliveryHeader  = "X-Vcsstar-Delivery"
	VCSStarSignatureHeader = "X-Vcsstar-Signature-256"
)

// maxVCSStarWebhookBody bounds a webhook body.
const maxVCSStarWebhookBody = 10 << 20

// vcsstarCallTimeout bounds one CSIL-RPC call.
const vcsstarCallTimeout = 30 * time.Second

// ErrVCSStarHeadMoved means the pull request head is not the head that the
// signed event names any more. A newer event names the new head.
var ErrVCSStarHeadMoved = errors.New("the pull request head moved after the event")

// ErrVCSStarReviewRevisionChanged means the requested review snapshot is obsolete.
var ErrVCSStarReviewRevisionChanged = errors.New("the pull request head or base changed before review evaluation")

// VCSStarClient is the VCSStar provider client.
type VCSStarClient struct {
	baseURL   string
	transport *vcsstarcsil.Transport
	prs       *api.PullRequestsClient
	statuses  *api.StatusesClient
	repos     *api.ReposClient
	meta      *api.MetaClient
	logger    *logrus.Logger
}

var _ Client = (*VCSStarClient)(nil)

// NewVCSStarClient makes a client for the VCSStar instance at config.BaseURL
// (the public URL, for example https://vcsstar.example.com). config.Token is
// the API token of the service account; it can be empty for webhook parsing
// only.
func NewVCSStarClient(config Config) (*VCSStarClient, error) {
	base := strings.TrimRight(strings.TrimSpace(config.BaseURL), "/")
	if base == "" {
		return nil, errors.New("vcsstar: the instance URL is not configured (REACTORCIDE_VCSSTAR_URL)")
	}
	if err := transportsecurity.ValidateURL(base, config.AllowInsecureTransport, "VCSStar API"); err != nil {
		return nil, err
	}
	logger := logrus.New()
	logger.SetFormatter(&logrus.JSONFormatter{})
	t := &vcsstarcsil.Transport{BaseURL: base, Token: config.Token, AllowInsecureTransport: config.AllowInsecureTransport,
		HTTPClient: &http.Client{Transport: config.Transport, Timeout: vcsstarCallTimeout}}
	return &VCSStarClient{
		baseURL: base, transport: t, logger: logger,
		prs: api.NewPullRequestsClient(t), statuses: api.NewStatusesClient(t),
		repos: api.NewReposClient(t), meta: api.NewMetaClient(t),
	}, nil
}

// GetProvider returns VCSStar.
func (c *VCSStarClient) GetProvider() Provider { return VCSStar }

// BaseURL returns the instance URL.
func (c *VCSStarClient) BaseURL() string { return c.baseURL }

// HasToken reports whether calls carry a token.
func (c *VCSStarClient) HasToken() bool { return c.transport.Token != "" }

func newCtx() api.Ctx {
	id, err := uuid.NewV7()
	if err != nil {
		id = uuid.New()
	}
	return api.Ctx{RequestId: id.String()}
}

// ParseRepoRef splits "org/name".
func vcsstarRepoRef(repo string) (api.RepoRef, error) {
	org, name, ok := strings.Cut(strings.Trim(repo, "/"), "/")
	if !ok || org == "" || name == "" || strings.Contains(name, "/") {
		return api.RepoRef{}, fmt.Errorf("vcsstar: repository %q is not org/name", repo)
	}
	return api.RepoRef{Org: org, Name: name}, nil
}

// ValidateWebhook checks X-Vcsstar-Signature-256 (HMAC-SHA256 of the raw
// body, hex, with the prefix "sha256=" or "hmac-sha256="). An empty secret is
// refused: an unsigned delivery is never valid.
func (c *VCSStarClient) ValidateWebhook(r *http.Request, secret string) error {
	if secret == "" {
		return errors.New("vcsstar: no webhook secret")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxVCSStarWebhookBody+1))
	if err != nil {
		return fmt.Errorf("vcsstar: reading body: %w", err)
	}
	return ValidateVCSStarSignature(body, r.Header.Get(VCSStarSignatureHeader), secret)
}

// ValidateVCSStarSignature checks one signature header against a body.
func ValidateVCSStarSignature(body []byte, header, secret string) error {
	if secret == "" {
		return errors.New("vcsstar: no webhook secret")
	}
	header = strings.TrimSpace(header)
	var hexSig string
	switch {
	case strings.HasPrefix(header, "sha256="):
		hexSig = strings.TrimPrefix(header, "sha256=")
	case strings.HasPrefix(header, "hmac-sha256="):
		hexSig = strings.TrimPrefix(header, "hmac-sha256=")
	default:
		return errors.New("vcsstar: missing or malformed signature")
	}
	got, err := hex.DecodeString(hexSig)
	if err != nil || len(got) != sha256.Size {
		return errors.New("vcsstar: malformed signature")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return errors.New("vcsstar: signature mismatch")
	}
	return nil
}

// VCSStarIdentity is a LinkKeys identity in an event.
type VCSStarIdentity struct {
	UserID      string `json:"user_id"`
	Domain      string `json:"domain"`
	Handle      string `json:"handle,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
}

// vcsstarShadowDomain is the domain of the identities that VCSStar makes for
// GitHub accounts of a mirrored repository. The handle is the GitHub login.
const vcsstarShadowDomain = "github.com"

// VCSStarActorLogin is the login that the coordinator records for a VCSStar
// identity. A GitHub shadow identity is "github/<login>", so the policies and
// identity links of the GitHub account apply to it (CanonicalActor). Any
// other identity is its key, user_id@domain.
func VCSStarActorLogin(userID, domain, handle string) string {
	if userID == "" {
		return ""
	}
	if strings.EqualFold(domain, vcsstarShadowDomain) && handle != "" && handle != "github-user" && !strings.Contains(handle, "/") {
		return string(GitHub) + "/" + handle
	}
	return userID + "@" + domain
}

func vcsstarLogin(id api.Identity) string {
	handle := ""
	if id.Handle != nil {
		handle = *id.Handle
	}
	return VCSStarActorLogin(id.UserId, id.Domain, handle)
}

// Login returns VCSStarActorLogin of the identity.
func (i *VCSStarIdentity) Login() string {
	if i == nil {
		return ""
	}
	return VCSStarActorLogin(i.UserID, i.Domain, i.Handle)
}

// CanonicalActor returns the provider and login of the account behind a
// login. A VCSStar login "github/<login>" is the GitHub account <login>.
// Every other login stays as it is.
func CanonicalActor(provider Provider, login string) (Provider, string) {
	if provider == VCSStar {
		if rest, ok := strings.CutPrefix(login, string(GitHub)+"/"); ok && rest != "" {
			return GitHub, rest
		}
	}
	return provider, login
}

// Key returns user_id@domain, the identity key of VCSStar.
func (i *VCSStarIdentity) Key() string {
	if i == nil || i.UserID == "" {
		return ""
	}
	return i.UserID + "@" + i.Domain
}

// VCSStarRepoRef is the repository of an event. Instance is empty for a
// repository of the sending instance.
type VCSStarRepoRef struct {
	Org      string `json:"org"`
	Name     string `json:"name"`
	Instance string `json:"instance,omitempty"`
}

// VCSStarCommit is one commit of a push payload.
type VCSStarCommit struct {
	ID          string `json:"id"`
	AuthorName  string `json:"author_name"`
	AuthorEmail string `json:"author_email"`
	MessageHead string `json:"message_head"`
	Signature   string `json:"signature"`
}

// VCSStarPayload is the union of the event payloads; Type names the arm.
type VCSStarPayload struct {
	Type string `json:"type"`
	// push and ref
	Ref     string          `json:"ref,omitempty"`
	Before  string          `json:"before,omitempty"`
	After   string          `json:"after,omitempty"`
	Forced  bool            `json:"forced,omitempty"`
	Commits []VCSStarCommit `json:"commits,omitempty"`
	// pull_request
	Number    uint64 `json:"number,omitempty"`
	HeadSHA   string `json:"head_sha,omitempty"`
	BaseSHA   string `json:"base_sha,omitempty"`
	BaseRef   string `json:"base_ref,omitempty"`
	State     string `json:"state,omitempty"`
	MergeKind string `json:"merge_kind,omitempty"`
	CommentID string `json:"comment_id,omitempty"`
	ReviewID  string `json:"review_id,omitempty"`
	// status
	SHA     string `json:"sha,omitempty"`
	Context string `json:"context,omitempty"`
}

// VCSStarEvent is the JSON form of a VCSStar outbox event. Lane and Seq name
// the event on its instance; a redelivery or a replay keeps them.
type VCSStarEvent struct {
	Lane    string           `json:"lane"`
	Seq     uint64           `json:"seq"`
	Kind    string           `json:"kind"`
	At      int64            `json:"at"`
	Actor   *VCSStarIdentity `json:"actor,omitempty"`
	Repo    *VCSStarRepoRef  `json:"repo,omitempty"`
	Org     string           `json:"org,omitempty"`
	Subject string           `json:"subject,omitempty"`
	Payload VCSStarPayload   `json:"payload"`
}

// ParseVCSStarEvent decodes a webhook body. It accepts only the JSON content
// type; an endpoint must be made with content_type "json".
func ParseVCSStarEvent(body []byte) (*VCSStarEvent, error) {
	var ev VCSStarEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return nil, fmt.Errorf("vcsstar: decoding event: %w", err)
	}
	if ev.Lane == "" || ev.Kind == "" {
		return nil, errors.New("vcsstar: event has no lane or kind")
	}
	return &ev, nil
}

// FullName returns org/name of the event repository.
func (e *VCSStarEvent) FullName() string {
	if e.Repo == nil {
		return ""
	}
	return e.Repo.Org + "/" + e.Repo.Name
}

// ReplayKey is the idempotency key of the event: the configured instance and
// the signed lane and sequence. Every delivery of one event to any endpoint
// has the same key.
func (e *VCSStarEvent) ReplayKey(instance string) string {
	return fmt.Sprintf("%s:%s:%s:%d", VCSStar, strings.ToLower(instance), e.Lane, e.Seq)
}

// vcsstarTriggerKinds are the kinds that can start CI. Every other kind
// (status_set, settings, mirror, membership, ...) starts nothing.
var vcsstarTriggerKinds = map[string]bool{
	"push": true, "tag_create": true,
	"pr_opened": true, "pr_reopened": true, "pr_head_moved": true, "pr_retargeted": true,
	"pr_ready_for_review": true, "pr_merged": true, "pr_closed": true,
}

// VCSStarKindTriggers reports whether a kind can start CI.
func VCSStarKindTriggers(kind string) bool { return vcsstarTriggerKinds[kind] }

// GenericEventFromVCSStar maps an event kind to the generic event type. A
// reopened pull request is opened again, as on GitHub. A retarget changes the
// base, so it is an update. Status events start nothing.
func GenericEventFromVCSStar(kind, ref string) EventType {
	switch kind {
	case "push":
		if strings.HasPrefix(ref, "refs/heads/") {
			return EventPush
		}
		if strings.HasPrefix(ref, "refs/tags/") {
			return EventTagCreated
		}
	case "tag_create":
		return EventTagCreated
	case "pr_opened", "pr_reopened":
		return EventPullRequestOpened
	case "pr_head_moved", "pr_retargeted", "pr_ready_for_review":
		return EventPullRequestUpdated
	case "pr_merged":
		return EventPullRequestMerged
	case "pr_closed":
		return EventPullRequestClosed
	}
	return EventUnknown
}

// vcsstarPRAction is the GitHub-style action name of a pull request kind.
func vcsstarPRAction(kind string) string {
	switch kind {
	case "pr_opened":
		return "opened"
	case "pr_reopened":
		return "reopened"
	case "pr_head_moved":
		return "synchronize"
	case "pr_retargeted":
		return "edited"
	case "pr_merged", "pr_closed":
		return "closed"
	}
	return strings.TrimPrefix(kind, "pr_")
}

// isZeroSHA is true for an absent revision.
func isZeroSHA(sha string) bool {
	return strings.Trim(sha, "0") == ""
}

// ParseWebhook decodes the event only. The coordinator uses ResolveEvent,
// which also reads the pull request from the API.
func (c *VCSStarClient) ParseWebhook(r *http.Request) (*WebhookEvent, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxVCSStarWebhookBody+1))
	if err != nil {
		return nil, err
	}
	ev, err := ParseVCSStarEvent(body)
	if err != nil {
		return nil, err
	}
	return c.ResolveEvent(r.Context(), ev, VCSStarResolveOptions{})
}

// VCSStarResolveOptions changes how ResolveEvent builds the event.
type VCSStarResolveOptions struct {
	// CheckoutURL, when set, replaces the clone URL of the base repository
	// (for example the GitHub mirror). A fork head keeps its VCSStar URL.
	CheckoutURL string
}

// ResolveEvent builds the coordinator event from a signed VCSStar event.
// For a pull request it reads the pull request with PullRequests/get, uses
// the API head repository, refs and revisions, and checks them against the
// signed payload. For a comment or a review it reads the row that the event
// names. It returns (nil, nil) for a kind that starts nothing.
func (c *VCSStarClient) ResolveEvent(ctx context.Context, ev *VCSStarEvent, opts VCSStarResolveOptions) (*WebhookEvent, error) {
	if ev.Repo == nil {
		return nil, nil
	}
	repoName := ev.FullName()
	event := &WebhookEvent{
		Provider:    VCSStar,
		EventType:   ev.Kind,
		SenderLogin: ev.Actor.Login(),
		Repository:  c.repositoryInfo(ev.Repo.Org, ev.Repo.Name, nil),
	}
	if repo, err := c.getRepo(ctx, ev.Repo.Org, ev.Repo.Name); err == nil {
		event.Repository = c.repositoryInfo(ev.Repo.Org, ev.Repo.Name, &repo)
	} else if !isVCSStarNotFound(err) {
		return nil, err
	}
	if opts.CheckoutURL != "" {
		event.Repository.CloneURL = opts.CheckoutURL
	}
	switch {
	case ev.Kind == "pr_comment":
		return c.resolveComment(ctx, ev, event)
	case ev.Kind == "pr_review":
		return c.resolveReview(ctx, ev, event)
	case strings.HasPrefix(ev.Kind, "pr_"):
		if !VCSStarKindTriggers(ev.Kind) {
			return nil, nil
		}
		pr, err := c.resolvePullRequest(ctx, repoName, ev)
		if err != nil {
			return nil, err
		}
		event.PullRequest = pr
		event.GenericEvent = GenericEventFromVCSStar(ev.Kind, "")
		return event, nil
	case ev.Kind == "push" || ev.Kind == "tag_create":
		p := ev.Payload
		push := &PushInfo{Ref: p.Ref, Before: p.Before, After: p.After, Forced: p.Forced,
			Created: isZeroSHA(p.Before), Deleted: isZeroSHA(p.After), Pusher: ev.Actor.Login()}
		if ev.Kind == "tag_create" {
			push.Forced = false
		}
		for _, commit := range p.Commits {
			push.Commits = append(push.Commits, Commit{ID: commit.ID, Message: commit.MessageHead,
				Author: commit.AuthorName, AuthorEmail: commit.AuthorEmail})
		}
		event.Push = push
		event.GenericEvent = GenericEventFromVCSStar(ev.Kind, p.Ref)
		return event, nil
	}
	return nil, nil
}

func (c *VCSStarClient) repositoryInfo(org, name string, repo *api.Repo) RepositoryInfo {
	info := RepositoryInfo{FullName: org + "/" + name,
		CloneURL: c.baseURL + "/" + url.PathEscape(org) + "/" + url.PathEscape(name) + ".git",
		HTMLURL:  c.baseURL + "/" + url.PathEscape(org) + "/" + url.PathEscape(name)}
	if repo != nil {
		if repo.HttpsUrl != "" {
			info.CloneURL = repo.HttpsUrl
		}
		if repo.SshUrl != nil {
			info.SSHURL = *repo.SshUrl
		}
		info.DefaultBranch = repo.DefaultBranch
	}
	return info
}

func (c *VCSStarClient) getRepo(ctx context.Context, org, name string) (api.Repo, error) {
	ctx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
	defer cancel()
	return c.repos.Get(ctx, api.GetRepoRequest{Ctx: newCtx(), Repo: api.RepoRef{Org: org, Name: name}})
}

func isVCSStarNotFound(err error) bool {
	var se *vcsstarcsil.ServiceError
	return errors.As(err, &se) && se.Code == 20
}

func (c *VCSStarClient) getPR(ctx context.Context, repo string, number int) (api.PullRequest, error) {
	ref, err := vcsstarRepoRef(repo)
	if err != nil {
		return api.PullRequest{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
	defer cancel()
	return c.prs.Get(ctx, api.PrRef{Ctx: newCtx(), Repo: ref, Number: uint64(number)})
}

// resolvePullRequest reads the pull request and matches it to the signed
// payload. The head of an open pull request must be the signed head; for a
// merge the merged commit must be known.
func (c *VCSStarClient) resolvePullRequest(ctx context.Context, repo string, ev *VCSStarEvent) (*PullRequestInfo, error) {
	number := int(ev.Payload.Number)
	if number <= 0 {
		return nil, errors.New("vcsstar: pull request event has no number")
	}
	pr, err := c.getPR(ctx, repo, number)
	if err != nil {
		return nil, fmt.Errorf("vcsstar: reading pull request %s#%d: %w", repo, number, err)
	}
	info := c.pullRequestInfo(ctx, repo, &pr)
	info.Action = vcsstarPRAction(ev.Kind)
	signedHead := ev.Payload.HeadSHA
	switch ev.Kind {
	case "pr_merged":
		if info.MergeSHA == "" {
			return nil, fmt.Errorf("vcsstar: merged pull request %s#%d has no merged commit", repo, number)
		}
		if signedHead != "" && signedHead != info.HeadSHA {
			return nil, fmt.Errorf("vcsstar: merged pull request %s#%d: head %s does not match the event head %s",
				repo, number, info.HeadSHA, signedHead)
		}
	case "pr_closed":
		// A closed pull request starts nothing that needs the head.
	default:
		if pr.State != "open" {
			return nil, fmt.Errorf("vcsstar: pull request %s#%d is %s, not open: %w", repo, number, pr.State, ErrVCSStarHeadMoved)
		}
		if signedHead != "" && signedHead != info.HeadSHA {
			return nil, fmt.Errorf("vcsstar: pull request %s#%d: %w (event %s, now %s)", repo, number,
				ErrVCSStarHeadMoved, signedHead, info.HeadSHA)
		}
	}
	return info, nil
}

// VCSStarBranchName gives the short branch name of a VCSStar branch ref.
// VCSStar names the head and base of a pull request with the full ref
// ("refs/heads/main"). GitHub uses the short name ("main"), and the project
// branch filters, the workflow branch and the ref classes use the short name.
// A short name also selects the branch for git fetch. Revisions are not
// changed. A push ref stays full, as on GitHub.
func VCSStarBranchName(ref string) string {
	return strings.TrimPrefix(ref, "refs/heads/")
}

func (c *VCSStarClient) pullRequestInfo(ctx context.Context, repo string, pr *api.PullRequest) *PullRequestInfo {
	info := &PullRequestInfo{
		Number: int(pr.Number), Title: pr.Title, State: pr.State, Draft: pr.Draft != nil && *pr.Draft,
		HeadSHA: pr.HeadSha, HeadRef: VCSStarBranchName(pr.Head.Ref), BaseSHA: pr.BaseSha, BaseRef: VCSStarBranchName(pr.BaseRef),
		AuthorLogin: vcsstarLogin(pr.Author),
		HTMLURL:     fmt.Sprintf("%s/%s/pulls/%d", c.baseURL, repo, pr.Number),
	}
	if pr.Body != nil {
		info.Description = *pr.Body
	}
	if pr.State == "merged" {
		info.State, info.Merged = "closed", true
	}
	if pr.MergedCommit != nil {
		info.MergeSHA = *pr.MergedCommit
	}
	headRepo := pr.Head.Repo.Org + "/" + pr.Head.Repo.Name
	foreignInstance := pr.Head.Repo.Instance != nil && *pr.Head.Repo.Instance != ""
	if !strings.EqualFold(headRepo, repo) || foreignInstance {
		head := c.repositoryInfo(pr.Head.Repo.Org, pr.Head.Repo.Name, nil)
		if !foreignInstance {
			if fork, err := c.getRepo(ctx, pr.Head.Repo.Org, pr.Head.Repo.Name); err == nil {
				head = c.repositoryInfo(pr.Head.Repo.Org, pr.Head.Repo.Name, &fork)
			}
		}
		info.HeadRepository = &head
	}
	return info
}

func (c *VCSStarClient) resolveComment(ctx context.Context, ev *VCSStarEvent, event *WebhookEvent) (*WebhookEvent, error) {
	number := int(ev.Payload.Number)
	if number <= 0 || ev.Payload.CommentID == "" {
		return nil, nil
	}
	ref, err := vcsstarRepoRef(ev.FullName())
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
	defer cancel()
	list, err := c.prs.ListComments(callCtx, api.PrRef{Ctx: newCtx(), Repo: ref, Number: uint64(number)})
	if err != nil {
		return nil, fmt.Errorf("vcsstar: listing comments of %s#%d: %w", ev.FullName(), number, err)
	}
	for _, comment := range list.Comments {
		if comment.Id != ev.Payload.CommentID {
			continue
		}
		event.SenderLogin = vcsstarLogin(comment.Author)
		event.IssueComment = &IssueCommentInfo{Action: "created", IssueNumber: number, Body: comment.Body,
			IsPullRequest: true, CommentID: stableObjectID(comment.Id), CommentKey: comment.Id}
		return event, nil
	}
	// A deleted comment carries no command.
	return nil, nil
}

func (c *VCSStarClient) resolveReview(ctx context.Context, ev *VCSStarEvent, event *WebhookEvent) (*WebhookEvent, error) {
	number := int(ev.Payload.Number)
	if number <= 0 || ev.Payload.ReviewID == "" {
		return nil, nil
	}
	ref, err := vcsstarRepoRef(ev.FullName())
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
	defer cancel()
	list, err := c.prs.ListReviews(callCtx, api.PrRef{Ctx: newCtx(), Repo: ref, Number: uint64(number)})
	if err != nil {
		return nil, fmt.Errorf("vcsstar: listing reviews of %s#%d: %w", ev.FullName(), number, err)
	}
	for _, review := range list.Reviews {
		if review.Id == nil || *review.Id != ev.Payload.ReviewID {
			continue
		}
		state := review.State
		if state == "comment" {
			state = "commented"
		}
		action := "submitted"
		if review.Invalidated != nil && *review.Invalidated {
			action, state = "dismissed", "dismissed"
		}
		info := &PullRequestReviewInfo{Action: action, PRNumber: number, ReviewID: stableObjectID(*review.Id),
			ReviewKey: *review.Id, State: state, CommitSHA: review.HeadSha, ReviewerLogin: vcsstarLogin(review.Reviewer)}
		if review.Body != nil {
			info.Body = *review.Body
		}
		event.SenderLogin = info.ReviewerLogin
		event.PullRequestReview = info
		return event, nil
	}
	return nil, nil
}

// stableObjectID gives a numeric ID for a VCSStar UUID, for fields that are
// numbers on GitHub. The UUID text stays in CommentKey/ReviewKey.
func stableObjectID(id string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	return int64(h.Sum64() & 0x7fffffffffffffff)
}

// ListOpenPullRequests lists the open pull requests into a base branch.
func (c *VCSStarClient) ListOpenPullRequests(ctx context.Context, repo, baseRef string) ([]*PullRequestInfo, error) {
	ref, err := vcsstarRepoRef(repo)
	if err != nil {
		return nil, err
	}
	state := "open"
	var out []*PullRequestInfo
	var cursor *string
	for page := 0; page < 20; page++ {
		limit := uint64(100)
		callCtx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
		result, err := c.prs.List(callCtx, api.ListPrRequest{Ctx: newCtx(), Repo: ref, State: &state,
			Page: &api.Page{Cursor: cursor, Limit: &limit}})
		cancel()
		if err != nil {
			return nil, fmt.Errorf("vcsstar: listing pull requests of %s: %w", repo, err)
		}
		for i := range result.PullRequests {
			pr := &result.PullRequests[i]
			if pr.State != "open" || VCSStarBranchName(pr.BaseRef) != VCSStarBranchName(baseRef) {
				continue
			}
			out = append(out, c.pullRequestInfo(ctx, repo, pr))
		}
		if result.NextCursor == nil || *result.NextCursor == "" {
			break
		}
		cursor = result.NextCursor
	}
	return out, nil
}

// vcsstarState maps a status to a VCSStar state with the GitHub mapping:
// running is pending, cancelled is error.
func vcsstarState(state StatusState) string {
	switch state {
	case StatusPending, StatusRunning:
		return "pending"
	case StatusSuccess:
		return "success"
	case StatusFailure:
		return "failure"
	default:
		return "error"
	}
}

// UpdateCommitStatus sets a status with Statuses/set. The base revision of
// the evaluation goes with it, so a merge check can refuse a result for an
// old base.
func (c *VCSStarClient) UpdateCommitStatus(ctx context.Context, repo string, update StatusUpdate) error {
	ref, err := vcsstarRepoRef(repo)
	if err != nil {
		return err
	}
	req := api.SetStatusRequest{Ctx: newCtx(), Repo: ref, Sha: update.SHA, Context: update.Context,
		State: vcsstarState(update.State)}
	if update.BaseSHA != "" && !isZeroSHA(update.BaseSHA) {
		base := update.BaseSHA
		req.BaseSha = &base
	}
	if update.TargetURL != "" {
		target := update.TargetURL
		req.TargetUrl = &target
	}
	if update.Description != "" {
		description := update.Description
		req.Description = &description
	}
	callCtx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
	defer cancel()
	if _, err := c.statuses.Set(callCtx, req); err != nil {
		return fmt.Errorf("vcsstar: setting status %q on %s@%s: %w", update.Context, repo, update.SHA, err)
	}
	return nil
}

// UpdatePRComment posts a comment.
func (c *VCSStarClient) UpdatePRComment(ctx context.Context, repo string, prNumber int, comment string) error {
	ref, err := vcsstarRepoRef(repo)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
	defer cancel()
	_, err = c.prs.Comment(callCtx, api.CommentRequest{Ctx: newCtx(), Repo: ref, Number: uint64(prNumber), Body: comment})
	return err
}

// UpsertPRCommentByMarker edits the comment that holds marker, or posts one.
func (c *VCSStarClient) UpsertPRCommentByMarker(ctx context.Context, repo string, prNumber int, marker, body string) error {
	ref, err := vcsstarRepoRef(repo)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
	defer cancel()
	list, err := c.prs.ListComments(callCtx, api.PrRef{Ctx: newCtx(), Repo: ref, Number: uint64(prNumber)})
	if err != nil {
		return err
	}
	for _, comment := range list.Comments {
		if marker != "" && strings.Contains(comment.Body, marker) {
			if comment.Body == body {
				return nil
			}
			_, err := c.prs.EditComment(callCtx, api.EditCommentRequest{Ctx: newCtx(), Repo: ref,
				Number: uint64(prNumber), CommentId: comment.Id, Body: body})
			return err
		}
	}
	_, err = c.prs.Comment(callCtx, api.CommentRequest{Ctx: newCtx(), Repo: ref, Number: uint64(prNumber), Body: body})
	return err
}

// GetPRInfo reads a pull request.
func (c *VCSStarClient) GetPRInfo(ctx context.Context, repo string, prNumber int) (*PullRequestInfo, error) {
	pr, err := c.getPR(ctx, repo, prNumber)
	if err != nil {
		return nil, err
	}
	return c.pullRequestInfo(ctx, repo, &pr), nil
}

// ListPRFiles lists the paths that a pull request changes, from the merge
// base (or the base) to the head.
func (c *VCSStarClient) ListPRFiles(ctx context.Context, repo string, pr *PullRequestInfo) ([]string, error) {
	ref, err := vcsstarRepoRef(repo)
	if err != nil {
		return nil, err
	}
	// The list operation can return a cached merge base after a push. Get
	// refreshes it. Use it only if both revisions still match the event.
	current, err := c.getPR(ctx, repo, pr.Number)
	if err != nil {
		return nil, err
	}
	if current.HeadSha != pr.HeadSHA || current.BaseSha != pr.BaseSHA {
		return nil, ErrVCSStarReviewRevisionChanged
	}
	base := current.BaseSha
	if current.MergeBaseSha != nil && *current.MergeBaseSha != "" {
		base = *current.MergeBaseSha
	}
	seen := map[string]bool{}
	var paths []string
	var cursor *string
	for page := 0; page < 50; page++ {
		callCtx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
		diff, err := c.repos.Diff(callCtx, api.DiffRequest{Ctx: newCtx(), Repo: ref, Base: base, Head: pr.HeadSHA,
			Page: &api.Page{Cursor: cursor}})
		cancel()
		if err != nil {
			return nil, err
		}
		for _, file := range diff.Files {
			for _, p := range []*string{file.OldPath, file.NewPath} {
				if p != nil && *p != "" && !seen[*p] {
					seen[*p] = true
					paths = append(paths, *p)
				}
			}
		}
		if diff.NextCursor == nil || *diff.NextCursor == "" {
			return paths, nil
		}
		cursor = diff.NextCursor
	}
	return nil, fmt.Errorf("vcsstar: the diff of %s#%d has too many pages", repo, pr.Number)
}

// VCSStarServerInfo is the identity of an instance.
type VCSStarServerInfo struct {
	Version, InstanceDomain, PublicURL, InstanceIdentity string
}

// ServerInfo reads Meta/server-info. It needs no token.
func (c *VCSStarClient) ServerInfo(ctx context.Context) (*VCSStarServerInfo, error) {
	callCtx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
	defer cancel()
	info, err := c.meta.ServerInfo(callCtx, api.Empty{Ctx: newCtx()})
	if err != nil {
		return nil, err
	}
	return &VCSStarServerInfo{Version: info.Version, InstanceDomain: info.InstanceDomain,
		PublicURL: info.PublicUrl, InstanceIdentity: info.InstanceIdentity}, nil
}

// ReadPRReportComment returns the ID and body of the shared report comment:
// the comment with commentID, else the first comment that holds marker.
func (c *VCSStarClient) ReadPRReportComment(ctx context.Context, repo string, prNumber int, commentID, marker string) (string, string, error) {
	ref, err := vcsstarRepoRef(repo)
	if err != nil {
		return "", "", err
	}
	callCtx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
	defer cancel()
	list, err := c.prs.ListComments(callCtx, api.PrRef{Ctx: newCtx(), Repo: ref, Number: uint64(prNumber)})
	if err != nil {
		return "", "", err
	}
	if commentID != "" && commentID != marker {
		for _, comment := range list.Comments {
			if comment.Id == commentID {
				return comment.Id, comment.Body, nil
			}
		}
	}
	for _, comment := range list.Comments {
		if marker != "" && strings.Contains(comment.Body, marker) {
			return comment.Id, comment.Body, nil
		}
	}
	return "", "", nil
}

// WritePRReportComment edits the comment with commentID, or posts a new
// one, and returns the comment ID.
func (c *VCSStarClient) WritePRReportComment(ctx context.Context, repo string, prNumber int, commentID, body string) (string, error) {
	ref, err := vcsstarRepoRef(repo)
	if err != nil {
		return "", err
	}
	callCtx, cancel := context.WithTimeout(ctx, vcsstarCallTimeout)
	defer cancel()
	if commentID != "" {
		comment, err := c.prs.EditComment(callCtx, api.EditCommentRequest{Ctx: newCtx(), Repo: ref, Number: uint64(prNumber),
			CommentId: commentID, Body: body})
		if err == nil {
			return comment.Id, nil
		}
		if !isVCSStarNotFound(err) {
			return "", err
		}
		// The comment was deleted: post a new one.
	}
	comment, err := c.prs.Comment(callCtx, api.CommentRequest{Ctx: newCtx(), Repo: ref, Number: uint64(prNumber), Body: body})
	if err != nil {
		return "", err
	}
	return comment.Id, nil
}
