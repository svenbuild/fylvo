package controllers

import (
	"github.com/cloudreve/Cloudreve/v4/service/fylvo"
	"github.com/gin-gonic/gin"
)

// FylvoSpace returns what needs space in the account.
func FylvoSpace(c *gin.Context) {
	service := ParametersFromContext[*fylvo.SpaceService](c, fylvo.SpaceParamCtx{})
	res, err := service.Get(c)
	fylvoRespond(c, res, err)
}
