package board

// ReportResponse is returned by POST /api/board/report to a reporting paired machine.
type ReportResponse struct {
	Changed         bool            `json:"changed"`
	MissingPreviews []string        `json:"missing_previews"`
	MissingContexts []string        `json:"missing_contexts,omitempty"`
	Actions         []ActionRequest `json:"actions"`
}

// ActionEnqueueRequest is the payload for POST /api/admin/board/action.
type ActionEnqueueRequest struct {
	TargetMachineID string `json:"target_machine_id"`
	Action          Action `json:"action"`
}

// ActionEnqueueResponse is returned by POST /api/admin/board/action.
type ActionEnqueueResponse struct {
	OK              bool   `json:"ok"`
	ID              string `json:"id"`
	TargetMachineID string `json:"target_machine_id"`
	ExpiresAt       uint64 `json:"expires_at"`
}

// MachineSummary summarizes one machine in GET /api/admin/board.
type MachineSummary struct {
	MachineID            string `json:"machine_id"`
	MachineName          string `json:"machine_name"`
	CollectedAt          uint64 `json:"collected_at"`
	ReceivedAt           uint64 `json:"received_at"`
	RemoteActionsEnabled bool   `json:"remote_actions_enabled"`
	Projects             int    `json:"projects"`
	Threads              int    `json:"threads"`
	WaitingOnYou         int    `json:"waiting_on_you"`
	Workstreams          int    `json:"workstreams"`
}

// AdminSnapshot is the aggregate snapshot returned by GET /api/admin/board.
type AdminSnapshot struct {
	Machines      []MachineSummary `json:"machines"`
	Reports       []MachineReport  `json:"reports"`
	RecentResults []ActionResult   `json:"recent_results"`
}

// ActionsSnapshot is returned by GET /api/admin/board/actions and the board_actions MCP tool.
type ActionsSnapshot struct {
	Pending       []ActionRequest `json:"pending"`
	Claimed       []ActionRequest `json:"claimed"`
	RecentResults []ActionResult  `json:"recent_results"`
}
