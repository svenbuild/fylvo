package fylvo

import (
	"context"
	"slices"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/constants"
	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/activity"
	"github.com/cloudreve/Cloudreve/v4/pkg/alerts"
	"github.com/cloudreve/Cloudreve/v4/pkg/auth"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	usersvc "github.com/cloudreve/Cloudreve/v4/service/user"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

const (
	// inboxDelay is how far "now" of the inbox lies in the past: the activity log is written in
	// batches, an upload of this moment may not be stored yet.
	inboxDelay = 10 * time.Second
	// inboxMaxAge is how far back the inbox looks.
	inboxMaxAge = 30 * 24 * time.Hour
	maxContacts = 50

	inboxShare  = "share"
	inboxUpload = "upload"
	inboxAlert  = "alert"
)

type (
	InboxParamCtx struct{}
	InboxService  struct {
		Since string `form:"since"`
		// Alerts: the client knows messages about the server, which go to admins only.
		Alerts bool `form:"alerts"`
	}

	InboxItem struct {
		Kind  string    `json:"kind"`
		ID    string    `json:"id"`
		At    time.Time `json:"at"`
		Who   string    `json:"who"`
		Name  string    `json:"name"`
		URI   string    `json:"uri"`
		Count int       `json:"count"`
	}

	InboxResponse struct {
		// Now is passed back as "since" the next time.
		Now   time.Time   `json:"now"`
		Items []InboxItem `json:"items"`
	}
)

// List returns the folders shared with the account and the uploads of visitors into its links
// after Since, newest first, and for admins what the server needs help with, for as long as it
// does. Without Since it otherwise only tells where to start.
func (s *InboxService) List(c *gin.Context) (*InboxResponse, error) {
	now := time.Now().UTC().Add(-inboxDelay)
	res := &InboxResponse{Now: now, Items: []InboxItem{}}
	dep := dependency.FromContext(c)
	u := inventory.UserFromContext(c)
	if s.Alerts && u.Edges.Group.Permissions.Enabled(int(types.GroupPermissionIsAdmin)) &&
		auth.CheckScope(c, types.ScopeAdminRead) == nil {
		for _, alert := range alerts.Active(c) {
			res.Items = append(res.Items, InboxItem{Kind: inboxAlert, ID: string(alert.Kind), At: alert.Since, Count: 1})
		}
	}
	if s.Since == "" {
		return res, nil
	}

	since, err := time.Parse(time.RFC3339, s.Since)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeParamErr, "unknown time", err)
	}
	if oldest := now.Add(-inboxMaxAge); since.Before(oldest) {
		since = oldest
	}
	isNew := func(at time.Time) bool { return at.After(since) && !at.After(now) }

	m := manager.NewFileManager(dep, u)
	defer m.Recycle()

	shares, err := newShares(c, dep, m, u, isNew)
	if err != nil {
		return nil, err
	}
	uploads, err := newUploads(c, dep, m, u, since, isNew)
	if err != nil {
		return nil, err
	}
	res.Items = append(append(res.Items, shares...), uploads...)
	slices.SortStableFunc(res.Items, func(a, b InboxItem) int { return b.At.Compare(a.At) })
	return res, nil
}

// joinedAt tells since when the share is open to the member.
func joinedAt(share *ent.Share, member *types.ShareMember) time.Time {
	if member.AddedAt != nil {
		return *member.AddedAt
	}
	return share.CreatedAt
}

func newShares(ctx context.Context, dep dependency.Dep, m manager.FileManager, u *ent.User,
	isNew func(time.Time) bool) ([]InboxItem, error) {
	shares, err := dep.ShareClient().ListForMember(ctx, u.ID)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to list shared folders", err)
	}

	items := []InboxItem{}
	for _, share := range shares {
		at := joinedAt(share, share.Props.Member(u.ID))
		if !isNew(at) {
			continue
		}
		id := hashid.EncodeShareID(dep.HashIDEncoder(), share.ID)
		uri, err := fs.NewUriFromString(fs.NewShareUri(id, ""))
		if err != nil {
			continue
		}
		// Whatever keeps the member from opening it, as a folder in the trash, keeps it out here.
		if _, err := m.Get(ctx, uri); err != nil {
			continue
		}
		items = append(items, InboxItem{Kind: inboxShare, ID: id, At: at.UTC(), Who: share.Edges.User.Nick,
			Name: share.Edges.File.Name, URI: uri.String(), Count: 1})
	}
	return items, nil
}

func newUploads(ctx context.Context, dep dependency.Dep, m manager.FileManager, u *ent.User, since time.Time,
	isNew func(time.Time) bool) ([]InboxItem, error) {
	entries, err := activityClient(dep).ListShareEntries(ctx, since, int(activity.FileUpload))
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to list uploads", err)
	}
	byShare := lo.GroupBy(lo.Filter(entries, func(e *ent.Activity, _ int) bool {
		return e.OwnerID == u.ID && e.UserID != u.ID && isNew(e.CreatedAt)
	}), func(e *ent.Activity) int { return e.ShareID })
	if len(byShare) == 0 {
		return nil, nil
	}

	shares, err := dep.ShareClient().GetByIDs(context.WithValue(ctx, inventory.LoadShareFile{}, true), lo.Keys(byShare))
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to list shares", err)
	}

	// What members add to a shared folder is their daily work, not a delivery. folders holds the
	// folder of every share that is left.
	folders := make(map[int]int, len(byShare))
	for id, uploads := range byShare {
		folders[id] = uploads[0].ParentID
	}
	for _, share := range shares {
		if share.Props.IsMemberOnly() || share.Edges.File == nil {
			delete(folders, share.ID)
			continue
		}
		folders[share.ID] = share.Edges.File.ID
	}
	// What came in stays when its link is removed. The log tells what the share was.
	if len(shares) < len(byShare) {
		removed, err := activityClient(dep).ListShareEntries(ctx, time.Now().Add(-inboxMaxAge), int(activity.ShareDelete))
		if err != nil {
			return nil, serializer.NewError(serializer.CodeDBError, "Failed to list removed shares", err)
		}
		for _, e := range removed {
			if _, ok := folders[e.ShareID]; !ok || e.OwnerID != u.ID || e.Content == nil {
				continue
			}
			if e.Content.Target == activity.ShareKindMembers {
				delete(folders, e.ShareID)
			} else {
				folders[e.ShareID] = e.FileID
			}
		}
	}

	items := []InboxItem{}
	for id, folderID := range folders {
		folder, err := m.TraverseFile(ctx, folderID)
		if err != nil || folder.OwnerID() != u.ID || folder.Uri(false).FileSystem() != constants.FileSystemMy {
			continue
		}

		uploads := byShare[id]
		who := ""
		if uploaders := lo.Uniq(lo.Map(uploads, func(e *ent.Activity, _ int) int { return e.UserID })); len(uploaders) == 1 && uploaders[0] != 0 {
			if uploader, ok := loadUsers(ctx, dep, uploaders)[uploaders[0]]; ok {
				who = uploader.Nick
			}
		}
		items = append(items, InboxItem{Kind: inboxUpload, ID: hashid.EncodeShareID(dep.HashIDEncoder(), id),
			At: uploads[0].CreatedAt.UTC(), Who: who, Name: folder.DisplayName(), URI: folder.Uri(false).String(), Count: len(uploads)})
	}
	return items, nil
}

// Contacts returns the owners of the folders shared with the account and the members of its own
// shared folders, most recent first, with as much of them as the search for people shows.
// Members of somebody else's folder do not see each other.
func Contacts(c *gin.Context) ([]usersvc.User, error) {
	dep := dependency.FromContext(c)
	u := inventory.UserFromContext(c)

	withMe, err := dep.ShareClient().ListForMember(c, u.ID)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to list shared folders", err)
	}
	byMe, err := dep.ShareClient().ListMemberShares(c, u.ID)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to list shared folders", err)
	}

	latest := make(map[int]time.Time)
	seen := func(uid int, at time.Time) {
		if uid != u.ID && at.After(latest[uid]) {
			latest[uid] = at
		}
	}
	for _, share := range withMe {
		seen(share.Edges.User.ID, joinedAt(share, share.Props.Member(u.ID)))
	}
	for _, share := range byMe {
		for i := range share.Props.Members {
			seen(share.Props.Members[i].UserID, joinedAt(share, &share.Props.Members[i]))
		}
	}

	people, err := dep.DBClient().User.Query().
		Where(user.IDIn(lo.Keys(latest)...), user.StatusEQ(user.StatusActive)).
		WithGroup().
		All(c)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to list people", err)
	}
	slices.SortStableFunc(people, func(a, b *ent.User) int { return latest[b.ID].Compare(latest[a.ID]) })
	return lo.Map(people[:min(len(people), maxContacts)], func(person *ent.User, _ int) usersvc.User {
		return usersvc.BuildUserRedacted(c, person, usersvc.RedactLevelUser, dep.HashIDEncoder())
	}), nil
}

// LeaveShare takes the current account off the member list of a shared folder. The owner can add
// it again.
func LeaveShare(c *gin.Context) error {
	uid := inventory.UserIDFromContext(c)
	share, err := dependency.FromContext(c).ShareClient().RemoveMember(c, hashid.FromContext(c), uid)
	if ent.IsNotFound(err) {
		return serializer.NewError(serializer.CodeNotFound, "Shared folder not found", err)
	}
	if err != nil {
		return serializer.NewError(serializer.CodeDBError, "Failed to leave the shared folder", err)
	}

	activity.RecordShare(c, activity.ShareUpdate, uid, share, nil)
	return nil
}
