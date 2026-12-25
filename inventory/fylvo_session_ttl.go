package inventory

import (
	"context"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
)

// Fylvo: the web app and the Android app stay signed in for 90 days without being used, as the
// desktop app does, instead of the 2 weeks of Cloudreve.
const (
	refreshTTLSetting       = "refresh_token_ttl"
	defaultRefreshTTL       = "7776000"
	upstreamRefreshTTL      = "1209600"
	refreshTTLRaisedSetting = "fylvo_refresh_ttl_raised"
)

func raiseSessionTTL(l logging.Logger, client *ent.Client, kv cache.Driver, ctx context.Context) error {
	return replaceOldDefault(l, client, kv, ctx, refreshTTLSetting, upstreamRefreshTTL, defaultRefreshTTL, refreshTTLRaisedSetting)
}
