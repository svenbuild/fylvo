package controllers

import (
	"github.com/cloudreve/Cloudreve/v4/service/admin"
	"github.com/cloudreve/Cloudreve/v4/service/fylvo"
	"github.com/gin-gonic/gin"
)

// FylvoInbox returns what others shared with the account or uploaded into its links.
func FylvoInbox(c *gin.Context) {
	service := ParametersFromContext[*fylvo.InboxService](c, fylvo.InboxParamCtx{})
	res, err := service.List(c)
	fylvoRespond(c, res, err)
}

// FylvoContacts returns the people the account shares folders with.
func FylvoContacts(c *gin.Context) {
	res, err := fylvo.Contacts(c)
	fylvoRespond(c, res, err)
}

// FylvoLeaveShare takes the account off the member list of a shared folder.
func FylvoLeaveShare(c *gin.Context) {
	fylvoRespond(c, nil, fylvo.LeaveShare(c))
}

// FylvoInvite returns a link with which a person sets the own password and is signed in.
func FylvoInvite(c *gin.Context) {
	service := ParametersFromContext[*admin.InviteService](c, admin.InviteParamCtx{})
	res, err := service.Invite(c)
	fylvoRespond(c, res, err)
}
