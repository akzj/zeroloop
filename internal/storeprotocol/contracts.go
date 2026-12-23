package storeprotocol

import "github.com/akzj/zeroloop/internal/centerprotocol"

type (
	Session           = centerprotocol.Session
	JobState          = centerprotocol.JobState
	JobSpec           = centerprotocol.JobSpec
	Result            = centerprotocol.Result
	Job               = centerprotocol.Job
	JobScope          = centerprotocol.JobScope
	AvailableExecutor = centerprotocol.AvailableExecutor
	JobOutputUpdate   = centerprotocol.JobOutputUpdate
	JobRead           = centerprotocol.JobRead
	ChatRef           = centerprotocol.ChatRef
	InboxDelivery     = centerprotocol.InboxDelivery
	ToolCallState     = centerprotocol.ToolCallState
	ToolCall          = centerprotocol.ToolCall
	ToolCallUpdate    = centerprotocol.ToolCallUpdate
)

const (
	Pending       = centerprotocol.Pending
	Claimed       = centerprotocol.Claimed
	Accepted      = centerprotocol.Accepted
	ResultUnknown = centerprotocol.ResultUnknown
	Finished      = centerprotocol.Finished
	Cancelled     = centerprotocol.Cancelled
	MaxJobOutput  = centerprotocol.MaxJobOutput
	MaxInboxBatch = centerprotocol.MaxInboxBatch
	ToolRunning   = centerprotocol.ToolRunning
	ToolCompleted = centerprotocol.ToolCompleted
	ToolFailed    = centerprotocol.ToolFailed
)
