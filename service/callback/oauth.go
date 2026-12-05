package callback

// OauthService OAuth storage policy authorization callback service
type OauthService struct {
	Code     string `form:"code"`
	Error    string `form:"error"`
	ErrorMsg string `form:"error_description"`
	Scope    string `form:"scope"`
}

//
//// GDriveAuth Google Drive updates the auth info
//func (service *OauthService) GDriveAuth(c *gin.Context) serializer.Response {
//	if service.Error != "" {
//		return serializer.ParamErrDeprecated(service.Error, nil)
//	}
//
//	// validate required scope
//	if missing, found := lo.Find[string](googledrive.RequiredScope, func(item string) bool {
//		return !strings.Contains(service.Scope, item)
//	}); found {
//		return serializer.ParamErrDeprecated(fmt.Sprintf("Missing required scope: %s", missing), nil)
//	}
//
//	policyID, ok := util.GetSession(c, "googledrive_oauth_policy").(uint)
//	if !ok {
//		return serializer.ErrDeprecated(serializer.CodeNotFound, "", nil)
//	}
//
//	util.DeleteSession(c, "googledrive_oauth_policy")
//
//	policy, err := model.GetPolicyByID(policyID)
//	if err != nil {
//		return serializer.ErrDeprecated(serializer.CodePolicyNotExist, "", nil)
//	}
//
//	client, err := googledrive.NewClient(&policy)
//	if err != nil {
//		return serializer.ErrDeprecated(serializer.CodeInternalSetting, "Failed to initialize Google Drive client", err)
//	}
//
//	credential, err := client.ObtainToken(c, service.Code, "")
//	if err != nil {
//		return serializer.ErrDeprecated(serializer.CodeInternalSetting, "Failed to fetch AccessToken", err)
//	}
//
//	// update the RefreshToken of the storage policy
//	client.Policy.AccessKey = credential.RefreshToken
//	if err := client.Policy.SaveAndClearCache(); err != nil {
//		return serializer.DBErrDeprecated("Failed to update RefreshToken", err)
//	}
//
//	cache.Deletes([]string{client.Policy.AccessKey}, googledrive.TokenCachePrefix)
//	return serializer.Response{}
//}

//func querySharePointSiteID(ctx context.Context, policy *model.Policy) error {
//client, err := onedrive.NewClient(policy)
//if err != nil {
//	return err
//}
//
//id, err := client.GetSiteIDByURL(ctx, client.Policy.OptionsSerialized.OdDriver)
//if err != nil {
//	return err
//}
//
//client.Policy.OptionsSerialized.OdDriver = fmt.Sprintf("sites/%s/drive", id)
//if err := client.Policy.SaveAndClearCache(); err != nil {
//	return err
//}

//return nil
//}
