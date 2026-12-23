package models

import "time"

// States of a pull request command run.
const (
	PRCommandRunRunning = "running"
	PRCommandRunDone    = "done"
	// PRCommandRunFailed is a command that was refused or had an error.
	PRCommandRunFailed = "failed"
	// PRCommandRunInterrupted is a run whose coordinator stopped before the
	// command ended. A part of its work can be done.
	PRCommandRunInterrupted = "interrupted"
)

// PRCommandRun is one run of a pull request command. It lets an operator read
// the result of a command that took longer than the HTTP request.
type PRCommandRun struct {
	RunID     string `gorm:"column:run_id;primaryKey;type:uuid;default:generate_ulid()"`
	OrgID     string `gorm:"type:uuid;not null"`
	ProjectID string `gorm:"type:uuid;not null"`
	PRNumber  int    `gorm:"column:pr_number;not null"`
	Command   string `gorm:"type:text;not null"`
	Channel   string `gorm:"type:text;not null"`
	// DedupeKey names the same command of the same person. Only one run with
	// the key is running at a time.
	DedupeKey string `gorm:"type:text;not null"`
	// SourceObject is the provider object that gave the command, if any.
	SourceObject *string `gorm:"type:text"`
	State        string  `gorm:"type:text;not null;default:running"`
	ErrorCode    string  `gorm:"type:text;not null;default:''"`
	Message      string  `gorm:"type:text;not null;default:''"`
	// Result is the JSON of approvals.Result.
	Result      []byte     `gorm:"type:jsonb;default:null"`
	CreatedAt   time.Time  `gorm:"autoCreateTime:false;default:now()"`
	HeartbeatAt time.Time  `gorm:"default:now()"`
	FinishedAt  *time.Time `gorm:"default:null"`
}

func (PRCommandRun) TableName() string { return "pr_command_runs" }
