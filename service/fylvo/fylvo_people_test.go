package fylvo

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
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

// joined dates the membership of the member.
func (e *activityEnv) joined(at time.Time) {
	props := &types.ShareProps{MemberOnly: true, Members: []types.ShareMember{{UserID: e.member.ID, CanEdit: true, AddedAt: &at}}}
	require.NoError(e.t, e.client.Share.UpdateOneID(e.shareID(e.memberShare)).SetProps(props).Exec(e.ctx))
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

// duringUpdate does something between reading a share and writing it.
type duringUpdate struct {
	inventory.ShareClient
	do func()
}

func (c *duringUpdate) Upsert(ctx context.Context, params *inventory.CreateShareParams) (*ent.Share, error) {
	c.do()
	return c.ShareClient.Upsert(ctx, params)
}

// editWhile edits the shared folder as its owner while do happens.
func (e *activityEnv) editWhile(args *manager.CreateShareArgs, do func()) *ent.Share {
	dep := dependency.NewDependency(dependency.WithLogger(e.dep.Logger()), dependency.WithConfigPath(filepath.Join(e.t.TempDir(), "conf.ini")),
		dependency.WithDbClient(e.client), dependency.WithKV(e.dep.KV()), dependency.WithHashIDEncoder(e.hasher),
		dependency.WithShareClient(&duringUpdate{e.dep.ShareClient(), do}))
	args.ExistedShareID, args.MemberOnly = e.shareID(e.memberShare), true
	share, err := manager.NewFileManager(dep, e.owner).CreateOrUpdateShare(context.WithValue(e.ctx, dependency.DepCtx{}, dep),
		e.uri("cloudreve://my/Shared"), args)
	require.NoError(e.t, err)
	return share
}

func TestLeavingWinsOverAnEditOfTheOwner(t *testing.T) {
	for name, members := range map[string]func(e *activityEnv) []types.ShareMember{
		"with members": func(e *activityEnv) []types.ShareMember {
			return []types.ShareMember{{UserID: e.member.ID}, {UserID: e.outsider.ID}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newActivityEnv(t)
			expires := time.Now().Add(time.Hour)
			share := e.editWhile(&manager.CreateShareArgs{Members: members(e), Expire: &expires}, func() {
				_, err := e.dep.ShareClient().RemoveMember(e.ctx, e.shareID(e.memberShare), e.member.ID)
				require.NoError(t, err)
			})
			require.NotNil(t, share.Expires, "the rest of the edit is stored")
			require.True(t, share.Props.IsMemberOnly())
			require.Nil(t, share.Props.Member(e.member.ID))
			require.Equal(t, members(e) != nil, share.Props.Member(e.outsider.ID) != nil)

			// The owner can add the person again.
			share, err := manager.NewFileManager(e.dep, e.owner).CreateOrUpdateShare(e.ctx, e.uri("cloudreve://my/Shared"), &manager.CreateShareArgs{
				ExistedShareID: e.shareID(e.memberShare), MemberOnly: true, Members: []types.ShareMember{{UserID: e.member.ID}}})
			require.NoError(t, err)
			require.NotNil(t, share.Props.Member(e.member.ID))
		})
	}
}
