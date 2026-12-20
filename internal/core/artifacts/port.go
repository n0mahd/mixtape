package artifacts

import (
	"fmt"
	"io"
)

// StoreErrorKind categorizes ArtifactStore failures.
type StoreErrorKind uint8

const (
	// StoreErrNotFound indicates no artifact by that name exists.
	StoreErrNotFound StoreErrorKind = iota + 1
	// StoreErrRefused indicates policy.May denied the operation.
	StoreErrRefused
	// StoreErrInvalid indicates invalid input.
	StoreErrInvalid
	// StoreErrSecret indicates the secret scanner blocked a file.
	StoreErrSecret
	// StoreErrQuota indicates the store quota would be exceeded.
	StoreErrQuota
	// StoreErrConflict indicates a conflict.
	StoreErrConflict
	// StoreErrIO indicates a storage adapter failure.
	StoreErrIO
)

// StoreError explains why an ArtifactStore operation failed.
type StoreError struct {
	Kind    StoreErrorKind
	Message string
	Refusal *Refusal
	Path    string
	Line    int
	Needed  uint64
	Quota   uint64
}

func (e StoreError) Error() string {
	switch e.Kind {
	case StoreErrNotFound:
		return "No artifact by that name."
	case StoreErrRefused:
		if e.Refusal != nil {
			return e.Refusal.Error()
		}
		return e.Message
	case StoreErrInvalid, StoreErrConflict:
		return e.Message
	case StoreErrSecret:
		return fmt.Sprintf("Line %d of %s looks like a key, token or password, so nothing was published. Take it out first.", e.Line, e.Path)
	case StoreErrQuota:
		return fmt.Sprintf("Artifacts are full: this needs %d bytes more than the %d-byte quota allows.", e.Needed, e.Quota)
	case StoreErrIO:
		return fmt.Sprintf("The artifact store failed: %s", e.Message)
	}
	return e.Message
}

// Unwrap exposes the underlying Refusal when Kind == StoreErrRefused.
func (e StoreError) Unwrap() error {
	if e.Refusal != nil {
		return *e.Refusal
	}
	return nil
}

// GCReport summarizes what an artifact garbage collection removed.
type GCReport struct {
	Blobs int
	Bytes uint64
}

// ShareMatch pairs a matching ShareLink with its owning SiteSlug.
type ShareMatch struct {
	Slug SiteSlug
	Link ShareLink
}

// ArtifactStore is the pure hexagonal persistence port for Mixtape Artifacts.
// Every mutating method accepts Publisher and enforces policy.May before writing.
type ArtifactStore interface {
	List(deleted bool) ([]Artifact, error)
	Get(slug SiteSlug) (*Artifact, error)
	Manifest(slug SiteSlug, v VersionNo) (*VersionManifest, error)
	OpenBlob(id BlobID) (io.ReadCloser, error)
	Generation() uint64
	GrantKey() [32]byte
	UsageBytes() uint64
	QuotaBytes() uint64
	Missing(blobs []BlobID) []BlobID
	PutBlob(by Publisher, expected *BlobID, maxBytes uint64, data io.Reader) (BlobID, error)
	Start(by Publisher, req PublishStart) (PublishStarted, error)
	Finish(by Publisher, req PublishFinish) (Published, error)
	Promote(by Publisher, slug SiteSlug, v VersionNo) (Artifact, error)
	SetVisibility(by Publisher, slug SiteSlug, vis Visibility) (Artifact, error)
	Shares(slug SiteSlug) ([]ShareLink, error)
	FindShare(tokenHash [32]byte) (*ShareMatch, error)
	CreateShare(by Publisher, slug SiteSlug, link ShareLink) (ShareLink, error)
	RevokeShare(by Publisher, slug SiteSlug, id string) error
	Comments(slug SiteSlug) ([]Comment, error)
	AddComment(by Publisher, slug SiteSlug, c NewComment) (Comment, error)
	ResolveComment(by Publisher, slug SiteSlug, id string, resolved bool) error
	Domains() ([]Domain, error)
	UpsertDomain(by Publisher, d Domain) error
	RemoveDomain(by Publisher, name string) error
	AttachDomain(by Publisher, name string, target DomainTarget) error
	Delete(by Publisher, slug SiteSlug) error
	Restore(by Publisher, slug SiteSlug) error
	PurgeExpired(now uint64) (int, error)
	GC() (GCReport, error)
}
