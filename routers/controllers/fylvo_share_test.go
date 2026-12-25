package controllers

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/cloudreve/Cloudreve/v4/service/share"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type noShares struct{ inventory.ShareClient }

// A failed deletion of several shares gives one answer, the error.
func TestBatchDeleteShareAnswersOnce(t *testing.T) {
	hasher, err := hashid.New("fylvo-test")
	require.NoError(t, err)
	w := httptest.NewRecorder()
	c, engine := gin.CreateTestContext(w)
	engine.ContextWithFallback = true
	c.Request = httptest.NewRequest("DELETE", "/api/v4/share", nil)
	util.WithValue(c, dependency.DepCtx{}, dependency.NewDependency(
		dependency.WithHashIDEncoder(hasher), dependency.WithShareClient(noShares{})))
	util.WithValue(c, share.BatchDeleteParamCtx{}, &share.BatchDeleteShareService{ShareIDs: []string{"not an id"}})

	BatchDeleteShare(c)

	var res map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res), w.Body.String())
	require.NotZero(t, res["code"])
}
