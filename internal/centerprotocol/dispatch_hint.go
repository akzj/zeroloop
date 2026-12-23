package centerprotocol

// DispatchHint prompts reconciliation. Delivery is best effort and grants
// no permission to run a job.
type DispatchHint struct{ ExecutorID string }
