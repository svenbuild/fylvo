package admin

// AdminListService dashboard list entries service
type (
	AdminListService struct {
		Page           int               `json:"page" binding:"min=1"`
		PageSize       int               `json:"page_size" binding:"min=1,required"`
		OrderBy        string            `json:"order_by"`
		OrderDirection string            `json:"order_direction"`
		Conditions     map[string]string `json:"conditions"`
		Searches       map[string]string `json:"searches"`
	}
	AdminListServiceParamsCtx struct{}
)
