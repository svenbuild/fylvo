package fylvo

import (
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/activity"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/stretchr/testify/require"
)

// Fylvo: what is new for an account, its contacts, and leaving a shared folder.

func (e *activityEnv) shareID(raw string) int {
	id, err := e.hasher.Decode(e.uri(raw).ID(""), hashid.ShareID)
	require.NoError(e.t, err)
	return id
}

func (e *activityEnv) inbox(u *ent.User, since time.Time) []InboxItem {
	res, err := (&InboxService{Since: since.Format(time.RFC3339Nano)}).List(e.as(u))
	require.NoError(e.t, err)
	require.WithinDuration(e.t, time.Now().Add(-inboxDelay), res.Now, 5*time.Second)
	return res.Items
}

// joined dates the membership of the member.
func (e *activityEnv) joined(at time.Time) {
	props := &types.ShareProps{MemberOnly: true, Members: []types.ShareMember{{UserID: e.member.ID, CanEdit: true, AddedAt: &at}}}
	require.NoError(e.t, e.client.Share.UpdateOneID(e.shareID(e.memberShare)).SetProps(props).Exec(e.ctx))
}

func (e *activityEnv) uploaded(actor, share int, at time.Time) {
	q := e.client.Activity.Create().SetType(int(activity.FileUpload)).SetCreatedAt(at).SetOwnerID(e.owner.ID).
		SetParentID(e.sharedID).SetShareID(share).SetContent(&types.ActivityContent{Name: "x.jpg"})
	if actor != 0 {
		q.SetUserID(actor)
	}
	require.NoError(e.t, q.Exec(e.ctx))
}

func TestInboxShares(t *testing.T) {
	e := newActivityEnv(t)
	hourAgo := time.Now().Add(-time.Hour)
	e.joined(hourAgo)

	items := e.inbox(e.member, hourAgo.Add(-time.Minute))
	require.Len(t, items, 1)
	require.WithinDuration(t, hourAgo, items[0].At, time.Second)
	items[0].At = time.Time{}
	require.Equal(t, InboxItem{Kind: "share", ID: e.uri(e.memberShare).ID(""), Who: "owner", Name: "Shared",
		URI: e.memberShare, Count: 1}, items[0])

	require.Empty(t, e.inbox(e.member, hourAgo), "seen already")
	require.Empty(t, e.inbox(e.outsider, hourAgo.Add(-time.Minute)))
	require.Empty(t, e.inbox(e.owner, hourAgo.Add(-time.Minute)))

	// Too fresh: it comes with the next call, so that nothing is told twice.
	e.joined(time.Now())
	require.Empty(t, e.inbox(e.member, hourAgo))

	// A folder in the trash is not shared any more.
	e.joined(hourAgo)
	require.NoError(t, manager.NewFileManager(e.dep, e.owner).Delete(e.ctx, []*fs.URI{e.uri("cloudreve://my/Shared")}))
	require.Empty(t, e.inbox(e.member, hourAgo.Add(-time.Minute)))
}

func TestInboxWithoutAStart(t *testing.T) {
	e := newActivityEnv(t)
	e.joined(time.Now().Add(-time.Hour))
	res, err := (&InboxService{}).List(e.as(e.member))
	require.NoError(t, err)
	require.Empty(t, res.Items)
	require.NotNil(t, res.Items, "an empty list, not null")

	_, err = (&InboxService{Since: "yesterday"}).List(e.as(e.member))
	requireAppCode(t, err, serializer.CodeParamErr)

	// Not further back than 30 days.
	e.joined(time.Now().Add(-40 * 24 * time.Hour))
	require.Empty(t, e.inbox(e.member, time.Now().Add(-50*24*time.Hour)))
}

func TestInboxUploads(t *testing.T) {
	e := newActivityEnv(t)
	link, members := e.shareID(e.link), e.shareID(e.memberShare)
	at := time.Now().Add(-time.Minute)
	e.uploaded(0, link, at.Add(-time.Hour)) // before
	e.uploaded(0, link, at)
	e.uploaded(0, link, at.Add(time.Second))
	e.uploaded(e.owner.ID, link, at)     // by the owner
	e.uploaded(e.member.ID, members, at) // by a member, in the shared folder

	items := e.inbox(e.owner, at.Add(-time.Second))
	require.Len(t, items, 1)
	require.WithinDuration(t, at.Add(time.Second), items[0].At, 10*time.Millisecond)
	items[0].At = time.Time{}
	require.Equal(t, InboxItem{Kind: "upload", ID: e.uri(e.link).ID(""), Name: "Shared", URI: "cloudreve://my/Shared", Count: 2}, items[0])
	require.Empty(t, e.inbox(e.outsider, at.Add(-time.Second)))

	// One signed-in visitor is named.
	e.uploaded(e.outsider.ID, link, at.Add(20*time.Second))
	items = e.inbox(e.owner, at.Add(10*time.Second))
	require.Len(t, items, 1)
	require.Equal(t, "outsider", items[0].Who)
}

func TestContacts(t *testing.T) {
	e := newActivityEnv(t)
	first, second := e.newUser("first"), e.newUser("second")
	early, late := time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	_, err := e.dep.ShareClient().Upsert(e.ctx, &inventory.CreateShareParams{OwnerID: e.owner.ID, FileID: e.privateID,
		Props: &types.ShareProps{MemberOnly: true, Members: []types.ShareMember{
			{UserID: first.ID, AddedAt: &early}, {UserID: second.ID, AddedAt: &late}}}})
	require.NoError(t, err)
	e.joined(late.Add(-time.Minute))

	require.NoError(t, e.dep.SettingClient().Set(e.ctx, map[string]string{"expose_user_email": "0"}))
	contacts := func(u *ent.User) []string {
		people, err := Contacts(e.as(u))
		require.NoError(t, err)
		nicks := []string{}
		for _, p := range people {
			require.Empty(t, p.Email, "only with expose_user_email")
			nicks = append(nicks, p.Nickname)
		}
		return nicks
	}
	require.Equal(t, []string{"second", "member", "first"}, contacts(e.owner))
	// Members see the owner, not each other.
	require.Equal(t, []string{"owner"}, contacts(first))
	require.Empty(t, contacts(e.outsider))

	require.NoError(t, e.client.User.UpdateOneID(second.ID).SetStatus("manual_banned").Exec(e.ctx))
	require.Equal(t, []string{"member", "first"}, contacts(e.owner))
}

func TestLeaveShare(t *testing.T) {
	e := newActivityEnv(t)
	leave := func(u *ent.User, raw string) error {
		c := e.as(u)
		util.WithValue(c, hashid.ObjectIDCtx{}, e.shareID(raw))
		return LeaveShare(c)
	}
	requireAppCode(t, leave(e.outsider, e.memberShare), serializer.CodeNotFound)
	requireAppCode(t, leave(e.owner, e.memberShare), serializer.CodeNotFound)
	requireAppCode(t, leave(e.member, e.link), serializer.CodeNotFound)

	member := func() error {
		_, err := manager.NewFileManager(e.dep, e.member).Get(e.ctx, e.uri(e.memberShare))
		return err
	}
	require.NoError(t, member())
	require.NoError(t, leave(e.member, e.memberShare))
	require.Error(t, member())
	requireAppCode(t, leave(e.member, e.memberShare), serializer.CodeNotFound)

	// The share stays, for its owner and the other members, and is no link.
	share, err := e.client.Share.Get(e.ctx, e.shareID(e.memberShare))
	require.NoError(t, err)
	require.True(t, share.Props.IsMemberOnly())
	require.Empty(t, share.Props.Members)
}

func TestMembersAreDatedOnce(t *testing.T) {
	e := newActivityEnv(t)
	m := manager.NewFileManager(e.dep, e.owner)
	old := time.Now().Add(-time.Hour)
	e.joined(old)

	share, err := m.CreateOrUpdateShare(e.ctx, e.uri("cloudreve://my/Shared"), &manager.CreateShareArgs{
		ExistedShareID: e.shareID(e.memberShare), MemberOnly: true,
		Members: []types.ShareMember{{UserID: e.member.ID}, {UserID: e.outsider.ID}}})
	require.NoError(t, err)
	require.WithinDuration(t, old, *share.Props.Member(e.member.ID).AddedAt, time.Millisecond)
	require.WithinDuration(t, time.Now(), *share.Props.Member(e.outsider.ID).AddedAt, 5*time.Second)
}
