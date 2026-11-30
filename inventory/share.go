package inventory

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/cloudreve/Cloudreve/v4/inventory/types"

	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/predicate"
	"github.com/cloudreve/Cloudreve/v4/ent/share"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/samber/lo"
)

type (
	// Ctx keys for eager loading options.
	LoadShareFile struct{}
	LoadShareUser struct{}
)

var (
	ErrShareLinkExpired  = fmt.Errorf("share link expired")
	ErrOwnerInactive     = fmt.Errorf("owner is inactive")
	ErrSourceFileInvalid = fmt.Errorf("source file is deleted")
	// Fylvo: no more room under the upload limit of a share link.
	ErrUploadLimitReached = fmt.Errorf("upload limit of the share link reached")
)

type (
	ShareClient interface {
		TxOperator
		// GetByIDs returns the shares with given ids.
		GetByIDs(ctx context.Context, ids []int) ([]*ent.Share, error)
		// GetByID returns the share with given id.
		GetByID(ctx context.Context, id int) (*ent.Share, error)
		// GetByIDUser returns the share with given id and user id.
		GetByIDUser(ctx context.Context, id, uid int) (*ent.Share, error)
		// GetByHashID returns the share with given hash id.
		GetByHashID(ctx context.Context, idRaw string) (*ent.Share, error)
		// Upsert creates or update a new share record.
		Upsert(ctx context.Context, params *CreateShareParams) (*ent.Share, error)
		// Viewed increase the view count of the share.
		Viewed(ctx context.Context, share *ent.Share) error
		// Downloaded increase the download count of the share.
		Downloaded(ctx context.Context, share *ent.Share) error
		// Delete deletes the share.
		Delete(ctx context.Context, shareId int) error
		// DeleteBatch deletes the shares with the given ids and returns them with their file.
		DeleteBatch(ctx context.Context, shareIds []int) ([]*ent.Share, error)
		// DeleteBatchByUserID deletes the shares with the given ids and user id and returns them
		// with their file.
		DeleteBatchByUserID(ctx context.Context, uid int, shareIds []int) ([]*ent.Share, error)
		// List returns a list of shares with the given args.
		List(ctx context.Context, args *ListShareArgs) (*ListShareResult, error)
		// CountByTimeRange counts the number of shares created in the given time range.
		CountByTimeRange(ctx context.Context, start, end *time.Time) (int, error)
		// ReserveUpload counts an upload of the given size against the share link it comes
		// in through, and refuses it if the upload limit of the link would be exceeded.
		ReserveUpload(ctx context.Context, shareID int, size int64) error
		// ListForMember returns the valid member-only shares that list the given user.
		ListForMember(ctx context.Context, uid int) ([]*ent.Share, error)
		// ListMemberShares Fylvo: returns the member-only shares the given user owns.
		ListMemberShares(ctx context.Context, ownerID int) ([]*ent.Share, error)
		// RemoveMember Fylvo: takes a user off the member list of a member-only share and
		// returns the share with its file. It fails with a not found error for anybody else.
		RemoveMember(ctx context.Context, shareID, uid int) (*ent.Share, error)
	}

	CreateShareParams struct {
		Existed         *ent.Share
		Password        string
		RemainDownloads int
		Expires         *time.Time
		OwnerID         int
		FileID          int
		Props           *types.ShareProps
		// Fylvo: the members of Existed stay as they are in the moment of the write.
		KeepMembers bool
	}

	ListShareArgs struct {
		*PaginationArgs
		UserID     int
		FileID     int
		PublicOnly bool
		// Fylvo: leave out member-only shares. They are not links and must not show up in a profile.
		HideMemberOnly bool
		ShareIDs       []int
	}
	ListShareResult struct {
		*PaginationResults
		Shares []*ent.Share
	}
)

func NewShareClient(client *ent.Client, dbType conf.DBType, hasher hashid.Encoder) ShareClient {
	return &shareClient{
		client:      client,
		hasher:      hasher,
		maxSQlParam: sqlParamLimit(dbType),
	}
}

type shareClient struct {
	maxSQlParam int
	client      *ent.Client
	hasher      hashid.Encoder
}

func (c *shareClient) SetClient(newClient *ent.Client) TxOperator {
	return &shareClient{client: newClient, hasher: c.hasher, maxSQlParam: c.maxSQlParam}
}

func (c *shareClient) GetClient() *ent.Client {
	return c.client
}

func (c *shareClient) CountByTimeRange(ctx context.Context, start, end *time.Time) (int, error) {
	if start == nil || end == nil {
		return c.client.Share.Query().Count(ctx)
	}

	return c.client.Share.Query().Where(share.CreatedAtGTE(*start), share.CreatedAtLT(*end)).Count(ctx)
}

func (c *shareClient) Upsert(ctx context.Context, params *CreateShareParams) (*ent.Share, error) {
	if params.Existed != nil {
		sharePropsMu.Lock()
		defer sharePropsMu.Unlock()

		// Fylvo: what came in over the link stays counted, as it is counted right now.
		if current, err := c.client.Share.Get(ctx, params.Existed.ID); err == nil && current.Props != nil && params.Props != nil {
			params.Props.Uploaded = current.Props.Uploaded
			// Whoever left the shared folder since it was read does not come back.
			params.Props.Members = lo.Filter(params.Props.Members, func(m types.ShareMember, _ int) bool {
				return params.Existed.Props.Member(m.UserID) == nil || current.Props.Member(m.UserID) != nil
			})
			if params.KeepMembers {
				params.Props.Members = current.Props.Members
			}
		}

		createQuery := c.client.Share.
			UpdateOne(params.Existed)
		if params.RemainDownloads > 0 {
			createQuery.SetRemainDownloads(params.RemainDownloads)
		} else {
			createQuery.ClearRemainDownloads()
		}
		if params.Expires != nil {
			createQuery.SetNillableExpires(params.Expires)
		} else {
			createQuery.ClearExpires()
		}

		if params.Props != nil {
			createQuery.SetProps(params.Props)
		}

		return createQuery.Save(ctx)
	}

	query := c.client.Share.
		Create().
		SetUserID(params.OwnerID).
		SetFileID(params.FileID)
	if params.Password != "" {
		query.SetPassword(params.Password)
	}
	if params.RemainDownloads > 0 {
		query.SetRemainDownloads(params.RemainDownloads)
	}
	if params.Expires != nil {
		query.SetNillableExpires(params.Expires)
	}
	if params.Props != nil {
		query.SetProps(params.Props)
	}

	return query.Save(ctx)
}

func (c *shareClient) GetByHashID(ctx context.Context, idRaw string) (*ent.Share, error) {
	id, err := c.hasher.Decode(idRaw, hashid.ShareID)
	if err != nil {
		return nil, fmt.Errorf("failed to decode hash id %q: %w", idRaw, err)
	}

	return c.GetByID(ctx, id)
}

func (c *shareClient) GetByID(ctx context.Context, id int) (*ent.Share, error) {
	s, err := withShareEagerLoading(ctx, c.client.Share.Query().Where(share.ID(id))).First(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query share %d: %w", id, err)
	}

	return s, nil
}

func (c *shareClient) GetByIDUser(ctx context.Context, id, uid int) (*ent.Share, error) {
	s, err := withShareEagerLoading(ctx, c.client.Share.Query().
		Where(share.ID(id))).
		Where(share.HasUserWith(user.ID(uid))).First(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query share %d: %w", id, err)
	}

	return s, nil
}

func (c *shareClient) GetByIDs(ctx context.Context, ids []int) ([]*ent.Share, error) {
	s, err := withShareEagerLoading(ctx, c.client.Share.Query().Where(share.IDIn(ids...))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query shares %v: %w", ids, err)
	}

	return s, nil
}

func (c *shareClient) DeleteBatch(ctx context.Context, shareIds []int) ([]*ent.Share, error) {
	return c.deleteBatch(ctx, share.IDIn(shareIds...))
}

func (c *shareClient) DeleteBatchByUserID(ctx context.Context, uid int, shareIds []int) ([]*ent.Share, error) {
	return c.deleteBatch(ctx, share.IDIn(shareIds...), share.HasUserWith(user.ID(uid)))
}

// deleteBatch deletes the shares matching where. Fylvo: it returns them with their file for the
// activity log, read in the same transaction as the delete, so only shares really deleted count.
func (c *shareClient) deleteBatch(ctx context.Context, where ...predicate.Share) ([]*ent.Share, error) {
	sc, tx, ctx, err := WithTx(ctx, c)
	if err != nil {
		return nil, err
	}

	deleted, err := sc.client.Share.Query().Where(where...).WithFile().All(ctx)
	if err == nil && len(deleted) > 0 {
		_, err = sc.client.Share.Delete().Where(share.IDIn(lo.Map(deleted, func(s *ent.Share, _ int) int {
			return s.ID
		})...)).Exec(ctx)
	}
	if err != nil {
		_ = Rollback(tx)
		return nil, err
	}

	return deleted, Commit(tx)
}

func (c *shareClient) Delete(ctx context.Context, shareId int) error {
	return c.client.Share.DeleteOneID(shareId).Exec(ctx)
}

// Viewed increments the view count of the share.
func (c *shareClient) Viewed(ctx context.Context, share *ent.Share) error {
	_, err := c.client.Share.UpdateOneID(share.ID).AddViews(1).Save(ctx)
	return err
}

// Downloaded increments the download count of the share.
func (c *shareClient) Downloaded(ctx context.Context, downloaded *ent.Share) error {
	stm := c.client.Share.
		UpdateOneID(downloaded.ID).
		AddDownloads(1)
	// Fylvo: the last download goes to one of several requests at the same moment.
	if downloaded.RemainDownloads != nil && *downloaded.RemainDownloads >= 0 {
		stm.Where(share.RemainDownloadsGT(0)).AddRemainDownloads(-1)
	}
	_, err := stm.Save(ctx)
	if ent.IsNotFound(err) {
		return ErrShareLinkExpired
	}
	return err
}

// memberOnlyShare matches shares whose props carry the member-only mark. The mark is only
// ever written as true, so its presence is enough.
func memberOnlyShare() *sql.Predicate {
	return sqljson.HasKey(share.FieldProps, sqljson.Path("member_only"))
}

func (c *shareClient) ListForMember(ctx context.Context, uid int) ([]*ent.Share, error) {
	ctx = context.WithValue(ctx, LoadShareFile{}, true)
	ctx = context.WithValue(ctx, LoadShareUser{}, true)
	shares, err := withShareEagerLoading(ctx, c.client.Share.Query().Where(predicate.Share(func(s *sql.Selector) {
		s.Where(memberOnlyShare())
	}))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query member shares: %w", err)
	}

	return lo.Filter(shares, func(s *ent.Share, _ int) bool {
		return s.Props.Member(uid) != nil && IsValidShare(s) == nil
	}), nil
}

func (c *shareClient) ListMemberShares(ctx context.Context, ownerID int) ([]*ent.Share, error) {
	return c.client.Share.Query().Where(share.HasUserWith(user.ID(ownerID)), predicate.Share(func(s *sql.Selector) {
		s.Where(memberOnlyShare())
	})).All(ctx)
}

func (c *shareClient) RemoveMember(ctx context.Context, shareID, uid int) (*ent.Share, error) {
	sharePropsMu.Lock()
	defer sharePropsMu.Unlock()

	s, err := c.client.Share.Query().Where(share.ID(shareID)).WithFile().First(ctx)
	if err != nil {
		return nil, err
	}
	if s.Props.Member(uid) == nil {
		return nil, &ent.NotFoundError{}
	}

	props := *s.Props
	props.Members = lo.Filter(props.Members, func(member types.ShareMember, _ int) bool { return member.UserID != uid })
	return s, c.client.Share.UpdateOneID(shareID).SetProps(&props).Exec(ctx)
}

// sharePropsMu makes changes to the props of a share one at a time. Counting an upload
// reads and rewrites all of them; without the lock it could write back settings the owner
// has just changed, for example switch uploads on again.
var sharePropsMu sync.Mutex

func (c *shareClient) ReserveUpload(ctx context.Context, shareID int, size int64) error {
	sharePropsMu.Lock()
	defer sharePropsMu.Unlock()

	s, err := c.client.Share.Get(ctx, shareID)
	if err != nil {
		return fmt.Errorf("failed to query share %d: %w", shareID, err)
	}

	if s.Props == nil {
		return nil
	}

	// Written so that no sum can overflow, whatever size a client declares.
	props := *s.Props
	if size < 0 || (props.UploadLimit > 0 && size > props.UploadLimit-props.Uploaded) {
		return ErrUploadLimitReached
	}

	props.Uploaded += min(size, math.MaxInt64-props.Uploaded)
	return c.client.Share.UpdateOneID(shareID).SetProps(&props).Exec(ctx)
}

// ShareDownloadCounted is set in the context of a download that was already counted: the download
// limit of the link is not checked again (Fylvo).
type ShareDownloadCounted struct{}

func IsValidShare(share *ent.Share) error {
	// Check if share is expired
	if err := IsShareExpired(share); err != nil {
		return err
	}

	// Check owner status
	owner, err := share.Edges.UserOrErr()
	if err != nil || owner.Status != user.StatusActive {
		// Owner already deleted, or not active.
		return ErrOwnerInactive
	}

	// Check source file status
	file, err := share.Edges.FileOrErr()
	if err != nil || file.FileChildren == 0 || file.OwnerID != owner.ID {
		// Source file already deleted
		return ErrSourceFileInvalid
	}

	return nil
}

func IsShareExpired(share *ent.Share) error {
	// Check if share is expired
	if (share.Expires != nil && share.Expires.Before(time.Now())) ||
		(share.RemainDownloads != nil && *share.RemainDownloads <= 0) {
		return ErrShareLinkExpired
	}

	return nil
}

func (c *shareClient) List(ctx context.Context, args *ListShareArgs) (*ListShareResult, error) {
	rawQuery := c.listQuery(args)
	query := withShareEagerLoading(ctx, rawQuery)

	var (
		shares        []*ent.Share
		err           error
		paginationRes *PaginationResults
	)
	if args.UseCursorPagination {
		shares, paginationRes, err = c.cursorPagination(ctx, query, args, 10)
	} else {
		shares, paginationRes, err = c.offsetPagination(ctx, query, args, 10)
	}

	if err != nil {
		return nil, fmt.Errorf("query failed with paginiation: %w", err)
	}

	return &ListShareResult{
		Shares:            shares,
		PaginationResults: paginationRes,
	}, nil
}

func (c *shareClient) cursorPagination(ctx context.Context, query *ent.ShareQuery, args *ListShareArgs, paramMargin int) ([]*ent.Share, *PaginationResults, error) {
	pageSize := capPageSize(c.maxSQlParam, args.PageSize, paramMargin)
	query.Order(getShareOrderOption(args)...)

	var (
		pageToken *PageToken
		err       error
	)
	if args.PageToken != "" {
		pageToken, err = pageTokenFromString(args.PageToken, c.hasher, hashid.ShareID)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid page token %q: %w", args.PageToken, err)
		}
	}
	queryPaged := getShareCursorQuery(args, pageToken, query)

	// Use page size + 1 to determine if there are more items to come
	queryPaged.Limit(pageSize + 1)

	logs, err := queryPaged.
		All(ctx)
	if err != nil {
		return nil, nil, err
	}

	// More items to come
	nextTokenStr := ""
	if len(logs) > pageSize {
		lastItem := logs[len(logs)-2]
		nextToken, err := getShareNextPageToken(c.hasher, lastItem, args)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to generate next page token: %w", err)
		}

		nextTokenStr = nextToken
	}

	return lo.Subset(logs, 0, uint(pageSize)), &PaginationResults{
		PageSize:      pageSize,
		NextPageToken: nextTokenStr,
		IsCursor:      true,
	}, nil
}

func (c *shareClient) offsetPagination(ctx context.Context, query *ent.ShareQuery, args *ListShareArgs, paramMargin int) ([]*ent.Share, *PaginationResults, error) {
	pageSize := capPageSize(c.maxSQlParam, args.PageSize, paramMargin)
	query.Order(getShareOrderOption(args)...)

	total, err := query.Clone().Count(ctx)
	if err != nil {
		return nil, nil, err
	}

	logs, err := query.Limit(pageSize).Offset(args.Page * args.PageSize).All(ctx)
	if err != nil {
		return nil, nil, err
	}

	return logs, &PaginationResults{
		PageSize:   pageSize,
		TotalItems: total,
		Page:       args.Page,
	}, nil
}

func (c *shareClient) listQuery(args *ListShareArgs) *ent.ShareQuery {
	query := c.client.Share.Query()
	if args.UserID > 0 {
		query.Where(share.HasUserWith(user.ID(args.UserID)))
	}

	if args.PublicOnly {
		query.Where(share.PasswordIsNil())
	}

	if args.HideMemberOnly {
		query.Where(predicate.Share(func(s *sql.Selector) {
			s.Where(sql.Not(memberOnlyShare()))
		}))
	}

	if args.FileID > 0 {
		query.Where(share.HasFileWith(file.ID(args.FileID)))
	}

	if len(args.ShareIDs) > 0 {
		query.Where(share.IDIn(args.ShareIDs...))
	}

	return query
}

// getShareNextPageToken returns the next page token for the given last share.
func getShareNextPageToken(hasher hashid.Encoder, last *ent.Share, args *ListShareArgs) (string, error) {
	token := &PageToken{
		ID: last.ID,
	}

	return token.Encode(hasher, hashid.EncodeShareID)
}

func getShareCursorQuery(args *ListShareArgs, token *PageToken, query *ent.ShareQuery) *ent.ShareQuery {
	o := &sql.OrderTermOptions{}
	getOrderTerm(args.Order)(o)

	predicates, ok := shareCursorQuery[args.OrderBy]
	if !ok {
		predicates = shareCursorQuery[share.FieldID]
	}

	if token != nil {
		query.Where(predicates[o.Desc](token))
	}

	return query
}

var shareCursorQuery = map[string]map[bool]func(token *PageToken) predicate.Share{
	share.FieldID: {
		true: func(token *PageToken) predicate.Share {
			return share.IDLT(token.ID)
		},
		false: func(token *PageToken) predicate.Share {
			return share.IDGT(token.ID)
		},
	},
}

func getShareOrderOption(args *ListShareArgs) []share.OrderOption {
	orderTerm := getOrderTerm(args.Order)
	switch args.OrderBy {
	case share.FieldViews:
		return []share.OrderOption{share.ByViews(orderTerm), share.ByID(orderTerm)}
	case share.FieldDownloads:
		return []share.OrderOption{share.ByDownloads(orderTerm), share.ByID(orderTerm)}
	case share.FieldRemainDownloads:
		return []share.OrderOption{share.ByRemainDownloads(orderTerm), share.ByID(orderTerm)}
	default:
		return []share.OrderOption{share.ByID(orderTerm)}
	}
}

func withShareEagerLoading(ctx context.Context, q *ent.ShareQuery) *ent.ShareQuery {
	if v, ok := ctx.Value(LoadShareFile{}).(bool); ok && v {
		q.WithFile(func(q *ent.FileQuery) {
			withFileEagerLoading(ctx, q)
		})
	}
	if v, ok := ctx.Value(LoadShareUser{}).(bool); ok && v {
		q.WithUser(func(q *ent.UserQuery) {
			withUserEagerLoading(ctx, q)
		})
	}

	return q
}
