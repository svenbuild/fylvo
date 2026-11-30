package admin

import (
	"errors"
	"strings"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/activity"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	usersvc "github.com/cloudreve/Cloudreve/v4/service/user"
	"github.com/gin-gonic/gin"
)

type (
	InviteParamCtx struct{}
	// InviteService Fylvo: makes a link with which a person sets the own password and is signed
	// in. The account is created when there is none with this address.
	InviteService struct {
		Email   string `json:"email" binding:"required,email"`
		GroupID int    `json:"group_id"`
	}
	InviteResponse struct {
		URL     string    `json:"url"`
		Expires time.Time `json:"expires"`
		Created bool      `json:"created"`
	}
)

func (s *InviteService) Invite(c *gin.Context) (*InviteResponse, error) {
	dep := dependency.FromContext(c)
	users := dep.UserClient()

	u, err := users.GetByEmail(c, s.Email)
	if err != nil && !ent.IsNotFound(err) {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to look for the account", err)
	}

	created := err != nil
	switch {
	case created:
		u, err = s.create(c)
	case u.Status == user.StatusInactive:
		// Whoever signed up with this address did not prove that it is theirs. The password
		// they chose must not work once the account is active.
		u.Status = user.StatusActive
		u, err = users.Upsert(c, u, randomPassword(), "", nil)
		if err == nil {
			activity.Record(c, activity.Entry{Type: activity.PasswordChange, UserID: inventory.UserIDFromContext(c),
				OwnerID: u.ID, Content: types.ActivityContent{Method: "admin"}, NoAddress: true})
		}
	case u.Status != user.StatusActive:
		return nil, serializer.NewError(serializer.CodeUserBaned, "This account has been blocked", nil)
	}
	if err != nil {
		return nil, serializer.KeepAppError(err, serializer.CodeDBError, "Failed to save the account")
	}

	res := &InviteResponse{Created: created}
	res.URL, res.Expires = usersvc.InviteURL(c, u)
	return res, nil
}

func (s *InviteService) create(c *gin.Context) (*ent.User, error) {
	dep := dependency.FromContext(c)
	groupID := s.GroupID
	if groupID == 0 {
		groupID = dep.SettingProvider().DefaultGroup(c)
	}
	group, err := dep.GroupClient().GetByID(c, groupID)
	if err != nil || group.ID == inventory.AnonymousGroupID {
		return nil, serializer.NewError(serializer.CodeGroupNotFound, "Group not found", err)
	}

	u, err := dep.UserClient().Create(c, &inventory.NewUserArgs{
		Email:         strings.ToLower(s.Email),
		PlainPassword: randomPassword(),
		Status:        user.StatusActive,
		GroupID:       group.ID,
	})
	if errors.Is(err, inventory.ErrUserEmailExisted) || errors.Is(err, inventory.ErrInactiveUserExisted) {
		return nil, serializer.NewError(serializer.CodeEmailExisted, "Email already in use", err)
	}
	return u, err
}

// randomPassword is a password nobody knows, until the person sets one with the link.
func randomPassword() string {
	return util.RandStringRunesCrypto(64)
}
