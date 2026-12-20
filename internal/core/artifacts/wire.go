package artifacts

import "encoding/json"

// WireFile describes one file in a PublishStart request.
type WireFile struct {
	Path   string `json:"path"`
	SHA256 BlobID `json:"sha256"`
	Size   uint64 `json:"size"`
}

// PublishStart is step 1 of the three-step artifact publish protocol.
type PublishStart struct {
	Slug        string     `json:"slug"`
	Title       *string    `json:"title,omitempty"`
	Description *string    `json:"description,omitempty"`
	Files       []WireFile `json:"files"`
	Config      *string    `json:"config,omitempty"`
	Message     *string    `json:"message,omitempty"`
	Target      Target     `json:"target"`
}

// UnmarshalJSON defaults Target to TargetLive when omitted.
func (p *PublishStart) UnmarshalJSON(data []byte) error {
	type alias PublishStart
	aux := alias{Target: TargetLive}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.Target == "" {
		aux.Target = TargetLive
	}
	*p = PublishStart(aux)
	return nil
}

// PublishStarted is the hub's response to step 1.
type PublishStarted struct {
	Draft    string   `json:"draft"`
	Missing  []BlobID `json:"missing"`
	Warnings []string `json:"warnings"`
}

// PublishFinish is step 3 of the publish protocol.
type PublishFinish struct {
	Draft string `json:"draft"`
}

// Published is returned when a version is committed.
type Published struct {
	Slug       string    `json:"slug"`
	Version    VersionNo `json:"version"`
	Target     Target    `json:"target"`
	TotalBytes uint64    `json:"total_bytes"`
	NewBytes   uint64    `json:"new_bytes"`
	Warnings   []string  `json:"warnings"`
}

// ArtifactSummary is one row in an ArtifactIndex listing.
type ArtifactSummary struct {
	Slug       string     `json:"slug"`
	Title      string     `json:"title"`
	Visibility Visibility `json:"visibility"`
	Live       *VersionNo `json:"live"`
	Preview    *VersionNo `json:"preview"`
	Latest     uint32     `json:"latest"`
	UpdatedAt  uint64     `json:"updated_at"`
	Shares     int        `json:"shares"`
	Deleted    bool       `json:"deleted"`
}

// ArtifactSummaryOf builds an ArtifactSummary from an Artifact and live share count.
func ArtifactSummaryOf(a Artifact, shares int) ArtifactSummary {
	return ArtifactSummary{
		Slug:       a.Slug.String(),
		Title:      a.Title,
		Visibility: a.Visibility.Effective(),
		Live:       a.Live,
		Preview:    a.Preview,
		Latest:     a.Latest,
		UpdatedAt:  a.UpdatedAt,
		Shares:     shares,
		Deleted:    a.DeletedAt != nil,
	}
}

// ArtifactIndex lists all artifacts and current quota usage.
type ArtifactIndex struct {
	Artifacts  []ArtifactSummary `json:"artifacts"`
	UsageBytes uint64            `json:"usage_bytes"`
	QuotaBytes uint64            `json:"quota_bytes"`
}

// Promote requests promoting Version to live.
type Promote struct {
	Version VersionNo `json:"version"`
}

// NewComment carries a comment submitted to an artifact.
type NewComment struct {
	Version VersionNo `json:"version"`
	Path    *string   `json:"path,omitempty"`
	Body    string    `json:"body"`
	ReplyTo *string   `json:"reply_to,omitempty"`
}
