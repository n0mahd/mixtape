package webviews

import (
	"html/template"
	"strings"
)

// MCPPendingApproval is one pending gateway tool approval row on mcp.html.
type MCPPendingApproval struct {
	ID      string
	Server  string
	Tool    string
	Machine string
	Expires string
}

// MCPKeyRow is one keystore secret row on mcp.html.
type MCPKeyRow struct {
	Name   string
	Set    bool
	UsedBy []string
}

// UsageNote formats which servers use this secret.
func (k MCPKeyRow) UsageNote() string {
	if len(k.UsedBy) == 0 {
		return ""
	}
	return "Used by " + strings.Join(k.UsedBy, ", ")
}

// MCPGridCell is one status cell in an MCP server's machine/agent matrix.
type MCPGridCell struct {
	Class string
	Words string
	Icon  template.HTML
}

// MCPGridRow is one machine row in an MCP server's machine/agent matrix.
type MCPGridRow struct {
	Machine string
	Hub     bool
	Cells   []MCPGridCell
}

// MCPLocalServerRow is one local MCP server row on mcp.html.
type MCPLocalServerRow struct {
	Name                string
	Description         string
	Meta                string
	Flag                string
	Mode                string
	Marks               []FormAgentInfo
	Notes               []string
	Runs                string
	Env                 []FactPair
	Needs               string
	Machines            string
	Grid                []MCPGridRow
	SuggestMachineScope bool
}

// MCPKeyRef references one secret name + whether it is currently set.
type MCPKeyRef struct {
	Name string
	Set  bool
}

// MCPGatewayServerRow is one hub or remote gateway MCP server row on mcp.html.
type MCPGatewayServerRow struct {
	Name        string
	Description string
	Flag        string
	Kind        string
	KindIcon    template.HTML
	Mode        string
	Marks       []FormAgentInfo
	Runs        string
	Env         []FactPair
	Keys        []MCPKeyRef
	Tools       string
	ToolCount   int
	Approve     string
	HealthClass string
	HealthLabel string
	Machines    string
	Grid        []MCPGridRow
	IsOAuth     bool
}

// MCPOutsideRow is one hub-local outside MCP server row on mcp.html.
type MCPOutsideRow struct {
	Name              string
	Agent             FormAgentInfo
	Machine           string
	File              string
	Transport         string
	Shown             string
	IsRemote          bool
	AlsoInMixtape     bool
	Stays             string
	Keyed             bool
	EnvNames          []string
	ManualCleanup     string
	Key               string
	ImportableKeyless bool
	GuidedURL         string
}

// MCPRemoteOutsideRow is one paired-machine outside MCP server row on mcp.html.
type MCPRemoteOutsideRow struct {
	Name               string
	Agent              FormAgentInfo
	Machine            string
	Config             string
	Transport          string
	Target             string
	IsRemoteURL        bool
	AlsoInMixtape      bool
	HasSecrets         bool
	Stays              string
	SecretEnvKeys      []string
	CleanupNotice      string
	ImportableKeyless  bool
	ImportableKeyedURL bool
	ReportKey          string
	GuidedURL          string
	KeepKey            string
}

// MCPView holds the full body model for mcp.html.
type MCPView struct {
	MetaURL          string
	PendingApprovals []MCPPendingApproval
	Problems         []string
	KeyFlash         string
	Keys             []MCPKeyRow
	Servers          []MCPLocalServerRow
	Gateway          []MCPGatewayServerRow
	Outside          []MCPOutsideRow
	RemoteOutside    []MCPRemoteOutsideRow
	Agents           []FormAgentInfo
	Base             string
	Machines         int
	StOK             template.HTML
	StSkipped        template.HTML
	StWarn           template.HTML
	StWait           template.HTML
	StOff            template.HTML
	UnifiedGateway   bool
	KLocal           template.HTML
	HubReach         string
	Key              template.HTML
	AllAgents        template.HTML
}

// MCPPage is the view model for mcp.html.
type MCPPage struct {
	Page Page
	V    MCPView
}

// MCPSecretChoice is a stored secret option on mcp_form.html.
type MCPSecretChoice struct {
	Name string
	Set  bool
}

// MCPMachineChoice is a machine checkbox option on mcp_form.html.
type MCPMachineChoice struct {
	Name    string
	Checked bool
	Paired  bool
}

// MCPForm holds all fields for mcp_form.html.
type MCPForm struct {
	Base               string
	Old                string
	Error              string
	Kind               string
	Name               string
	Description        string
	URL                string
	AuthMode           string
	Secrets            []MCPSecretChoice
	KeySelect          string
	KeyCustom          string
	HeaderMode         string
	HeaderName         string
	HasOAuthOverrides  bool
	OAuthScopes        string
	OAuthClientID      string
	OAuthClientSecret  string
	OAuthTokenKey      string
	OAuthAuthorizeURL  string
	OAuthTokenURL      string
	Command            string
	Args               string
	Env                string
	Requires           string
	Network            bool
	HasGatewayPolicy   bool
	Tools              string
	ApproveTools       string
	ApproveDestructive bool
	Mode               string
	Agents             []FormAgentChoice
	MachinesMode       string
	Machines           []MCPMachineChoice
	MachinesExtra      string
}

// MCPFormPage is the view model for mcp_form.html.
type MCPFormPage struct {
	Page       Page
	F          MCPForm
	SendOnSave bool
}

// MCPBringKeyPage is the view model for mcp_bring_key.html.
type MCPBringKeyPage struct {
	Page            Page
	KeyField        string
	File            string
	Name            string
	Kind            string
	Entry           string
	RemovesOriginal bool
	AgentName       string
	CopyAt          string
	ManualCleanup   string
	After           string
	Agent           string
	Hash            string
	Base            string
}

// MCPApprovalDetail holds details of one gateway tool approval request on mcp_approve.html.
type MCPApprovalDetail struct {
	ID              string
	CallRef         string
	Machine         string
	Server          string
	Tool            string
	StateLabel      string
	Expires         string
	ArgumentsPretty string
	Pending         bool
}

// MCPApprovePage is the view model for mcp_approve.html.
type MCPApprovePage struct {
	Page  Page
	Flash string
	Error string
	Req   *MCPApprovalDetail
}

// MCPToolRow is one discovered MCP tool row on mcp_tools.html.
type MCPToolRow struct {
	Name             string
	Description      string
	EffectLabel      string
	RequiresApproval bool
	Params           string
	SchemaPretty     string
	SampleJSON       string
}

// MCPToolsPage is the view model for mcp_tools.html.
type MCPToolsPage struct {
	Page           Page
	Server         string
	Kind           string
	HealthClass    string
	HealthLabel    string
	CheckedWhen    string
	HealthError    string
	IsOAuth        bool
	OAuthConnected bool
	TryTool        string
	TryInput       string
	TryOutput      string
	TryError       string
	Tools          []MCPToolRow
}

// MCPConnectPage is the view model for mcp_connect.html.
type MCPConnectPage struct {
	Page        Page
	Flash       string
	Error       string
	Used        bool
	RequestedBy string
	Note        string
	SecretName  string
	OAuthServer string
	LinkID      string
}

// MCPActivityRow is one gateway call log row on mcp_activity.html.
type MCPActivityRow struct {
	When         string
	Server       string
	Tool         string
	Machine      string
	VerdictClass string
	VerdictLabel string
	Duration     string
	Reason       string
	CallRef      string
}

// MCPActivityPage is the view model for mcp_activity.html.
type MCPActivityPage struct {
	Page         Page
	PendingCount int
	Q            string
	Server       string
	Servers      []string
	Machine      string
	Machines     []string
	Verdict      string
	Rows         []MCPActivityRow
}

// HasFilters reports whether any activity filter is currently active.
func (p MCPActivityPage) HasFilters() bool {
	return p.Q != "" || p.Server != "" || p.Machine != "" || p.Verdict != ""
}
