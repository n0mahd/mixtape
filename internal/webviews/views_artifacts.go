package webviews

// ArtifactFilterLink is a filter tab or artifact tab link.
type ArtifactFilterLink struct {
	Href   string
	Label  string
	Active bool
}

// ArtifactListRow is one published artifact row on artifacts.html.
type ArtifactListRow struct {
	Href    string
	Title   string
	Slug    string
	Live    string
	Updated string
	Vis     string
	Shares  int
}

// DeletedArtifactRow is one soft-deleted artifact row on artifacts.html.
type DeletedArtifactRow struct {
	Title   string
	Slug    string
	Deleted string
}

// ArtifactsPage is the view model for artifacts.html.
type ArtifactsPage struct {
	Page         Page
	Flash        string
	Usage        string
	Quota        string
	DomainsCount int
	Filters      []ArtifactFilterLink
	EmptyLine    string
	Rows         []ArtifactListRow
	Deleted      []DeletedArtifactRow
}

// ArtifactsOffPage is the view model for artifacts_off.html.
type ArtifactsOffPage struct {
	Page Page
}

// ArtifactVersionRow is one version entry on artifact.html.
type ArtifactVersionRow struct {
	N        int
	Selected bool
	Live     bool
	Preview  bool
	Href     string
	Message  string
	By       string
	At       string
	Files    int
	Size     string
}

// ArtifactFileRow is one file entry on artifact.html's Files tab.
type ArtifactFileRow struct {
	Href string
	Path string
	MIME string
	Size string
}

// ArtifactCommentRow is one review comment on artifact.html's Comments tab.
type ArtifactCommentRow struct {
	ID       string
	Version  int
	Path     string
	By       string
	At       string
	Body     string
	Resolved bool
}

// ArtifactShareRow is one share link entry on artifact.html's Sharing tab.
type ArtifactShareRow struct {
	ID       string
	Label    string
	State    string
	Version  string
	Expires  string
	Password bool
	Live     bool
}

// ArtifactAttachedDomain is one attached custom domain entry on artifact.html.
type ArtifactAttachedDomain struct {
	Name   string
	Status string
}

// ArtifactPage is the view model for artifact.html.
type ArtifactPage struct {
	Page              Page
	Flash             string
	Description       string
	Title             string
	Slug              string
	Vis               string
	OpenHref          string
	ExportHref        string
	SeenByOthers      bool
	Tab               string
	Tabs              []ArtifactFilterLink
	Shown             int
	FrameSrc          string
	Versions          []ArtifactVersionRow
	MoreVersions      int
	Files             []ArtifactFileRow
	Comments          []ArtifactCommentRow
	Public            bool
	Listener          bool
	PublicURLs        []string
	NewLink           string
	Shares            []ArtifactShareRow
	SharesReady       bool
	Attached          []ArtifactAttachedDomain
	AttachableDomains []string
}

// DNSRecordRow is one DNS setup row (Type, Name, Value) on artifacts_domains.html.
type DNSRecordRow struct {
	Type  string
	Name  string
	Value string
}

// ProxySnippet is one reverse-proxy config snippet on artifacts_domains.html.
type ProxySnippet struct {
	ID    string
	Label string
	Text  string
}

// ArtifactDomainRow is one configured custom domain card on artifacts_domains.html.
type ArtifactDomainRow struct {
	Name                 string
	OK                   bool
	Status               string
	Target               string
	TargetValue          string
	Checked              string
	VerifiedPendingProxy bool
	Points               []string
	Problem              string
	Open                 bool
	Wildcard             bool
	Records              []DNSRecordRow
	Snippets             []ProxySnippet
}

// ArtifactsDomainsPage is the view model for artifacts_domains.html.
type ArtifactsDomainsPage struct {
	Page              Page
	Flash             string
	Listener          bool
	ListenerNext      string
	Bind              string
	BindInput         string
	BindFromFile      bool
	ShareURL          string
	PublicURLFromFile bool
	Targets           []TargetOption
	SelectedTarget    string
	Rows              []ArtifactDomainRow
}
