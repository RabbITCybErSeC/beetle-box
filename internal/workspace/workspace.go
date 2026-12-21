package workspace

import (
	"context"
	"io"
	"time"
)

// Manager handles isolated host-side workspace snapshots, validated tar-stream
// diffs against the trusted baseline, and explicit host exports (BB-02, BB-08).
type Manager interface {
	// ResolveCommit resolves a ref (empty means HEAD) to a full commit SHA.
	ResolveCommit(ctx context.Context, repoPath, ref string) (string, error)
	PrepareSnapshot(ctx context.Context, req SnapshotRequest) (Snapshot, error)
	ArchiveStream(ctx context.Context, snap Snapshot) (io.ReadCloser, error)
	ComputeDiff(ctx context.Context, snap Snapshot, guestWorkspaceTar io.Reader) (ChangeSet, error)
	ExportDiff(ctx context.Context, snap Snapshot, guestWorkspaceTar io.Reader, req ExportRequest) (ExportResult, error)
	ValidateCopyPath(root, relPath string, allowSymlinkEscape bool) (string, error)
}

// SnapshotRequest configures creation of a committed Git snapshot for a sandbox.
type SnapshotRequest struct {
	SandboxID       string
	RepoPath        string
	Commit          string
	ExcludePatterns []string
}

// Snapshot represents an isolated host-side committed workspace baseline.
type Snapshot struct {
	ID          string
	SandboxID   string
	RepoPath    string
	Commit      string
	SnapshotDir string
	CreatedAt   time.Time
	FileCount   int
	TotalBytes  int64
}

// ChangeKind classifies a file change between baseline snapshot and guest workspace.
type ChangeKind string

const (
	ChangeAdded    ChangeKind = "added"
	ChangeModified ChangeKind = "modified"
	ChangeDeleted  ChangeKind = "deleted"
)

// FileChange describes a single regular file change eligible for review/export.
type FileChange struct {
	Path        string
	Kind        ChangeKind
	Size        int64
	Mode        uint32
	UnifiedDiff string
	IsBinary    bool
}

// UnsupportedChange describes a filesystem entry (e.g. symlink, binary, or device node)
// flagged during host-side review and never silently dropped (BB-02).
type UnsupportedChange struct {
	Path   string
	Reason string
}

// ChangeSet summarizes all detected changes and unsupported entries against a Snapshot.
type ChangeSet struct {
	Snapshot   Snapshot
	StagingDir string `json:"-"`
	// ReviewID fingerprints the reviewed paths, kinds, modes, exportable bytes and
	// unsupported entries so an export can prove it still matches this review.
	ReviewID    string `json:"-"`
	Changes     []FileChange
	Unsupported []UnsupportedChange
}

// ExportRequest specifies how to export reviewed changes to a user-selected host path.
type ExportRequest struct {
	DestPath  string
	Paths     []string
	Overwrite bool
	// ReviewID is the ChangeSet.ReviewID the caller reviewed. It is empty for
	// direct CLI exports that review and export in one step.
	ReviewID string
	// RequireReview rejects an export that does not carry a review identity.
	RequireReview bool
}

// ExportResult reports which paths were exported, skipped, or unsupported.
type ExportResult struct {
	Exported    []string
	Skipped     []string
	Unsupported []UnsupportedChange
}
