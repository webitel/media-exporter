package export

import "time"

type (
	Status string
	Type   string
	Format string
)

const (
	StatusInProgress Status = "in_progress"
	StatusPaused     Status = "paused"
	StatusCompleted  Status = "completed"
	StatusFailed     Status = "failed"
	StatusCanceled   Status = "canceled"
	StatusExpired    Status = "expired"
)

const TypeCases Type = "cases"

const (
	FormatCSV  Format = "csv"
	FormatXLSX Format = "xlsx"
)

const (
	PausedTTL = 2 * time.Hour
	ResultTTL = 24 * time.Hour
	PageSize  = 500
)

const (
	ErrIDAlreadyActive = "export.already_active"
	ErrIDInvalidState  = "export.invalid_state"
	ErrIDNotFound      = "export.not_found"
	ErrIDGone          = "export.gone"
	ErrIDSourceFailed  = "export.source_failed"
	ErrIDSessionLost   = "export.session_lost"
	ErrIDFormatInvalid = "export.format.invalid"
	ErrIDTypeInvalid   = "export.type.invalid"
	ErrIDParamsInvalid = "export.params.invalid"
)

type Job struct {
	ID              int64
	DomainID        int64
	CreatedBy       int64
	Type            Type
	Format          Format
	Separator       string
	Params          []byte
	Status          Status
	NextPage        int32
	Processed       int64
	CancelRequested bool
	ErrorID         string
	ErrorMessage    string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	PausedAt        *time.Time
	CompletedAt     *time.Time
}

func (j *Job) ExpiresAt() *time.Time {
	if j.Status != StatusPaused || j.PausedAt == nil {
		return nil
	}

	at := j.PausedAt.Add(PausedTTL)

	return &at
}

func (j *Job) FileName() string {
	return string(j.Type) + "_" + j.CreatedAt.UTC().Format("2006-01-02_15-04-05") + "." + string(j.Format)
}

type NewJob struct {
	Type      Type
	Format    Format
	Separator string
	Params    []byte
	Token     string
}

type ClaimedJob struct {
	Job

	Token string
}

type PausedToken struct {
	JobID int64
	Token string
}

type Page struct {
	Data  []byte
	Count int64
	Next  bool
}
