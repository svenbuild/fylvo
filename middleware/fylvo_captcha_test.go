package middleware

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type noReCaptchaSecret struct{ setting.Provider }

func (noReCaptchaSecret) CaptchaType(context.Context) setting.CaptchaType {
	return setting.CaptchaReCaptcha
}
func (noReCaptchaSecret) ReCaptcha(context.Context) *setting.ReCaptcha { return &setting.ReCaptcha{} }

// Without a secret the server cannot check the captcha. The browser is told so.
func TestCaptchaWithoutSecretIsAnswered(t *testing.T) {
	logger := logging.NewConsoleLogger(logging.LevelError)
	w := httptest.NewRecorder()
	c, engine := gin.CreateTestContext(w)
	engine.ContextWithFallback = true
	c.Request = httptest.NewRequest("POST", "/api/v4/session/token", strings.NewReader(`{"captcha":"x"}`))
	util.WithValue(c, dependency.DepCtx{}, dependency.NewDependency(
		dependency.WithLogger(logger), dependency.WithSettingProvider(noReCaptchaSecret{})))
	util.WithValue(c, logging.LoggerCtx{}, logger)

	CaptchaRequired(func(*gin.Context) bool { return true })(c)

	require.True(t, c.IsAborted())
	var res serializer.Response
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res), "empty answer")
	require.Equal(t, serializer.CodeCaptchaError, res.Code)
}
