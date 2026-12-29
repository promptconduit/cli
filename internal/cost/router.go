package cost

// CursorRouterModel is the id Cursor's hooks report when Cursor Router (Auto on
// Teams and Enterprise plans) picks the model. Cursor bills Balance and
// Intelligence at the routed model's list price and Cost from the plan's pool,
// and the hook payload names only the selected id. No single rate is right, so
// it stays out of the rate table on purpose.
const CursorRouterModel = "auto-smart"

// RouterNote explains why a router id has no price, or returns "" when models
// holds none.
func RouterNote(models ...string) string {
	for _, m := range models {
		if m == CursorRouterModel {
			return CursorRouterModel + " is Cursor Router: Cursor picks a model per request and its hooks don't say which, so it can't be priced. See Cursor's usage dashboard for the real cost."
		}
	}
	return ""
}
