#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
case "${1:-short}" in
short)
  exec go test -timeout 15s -run '^Test(Budget|Usage|LeaseBounded|TimeoutNot|Outbox|PausedIdleAndConcurrentResume|PushedJob)' ./pkg/engine ./internal/store ./internal/workeragent ./internal/workeragent/jsonstore ./internal/executor/centerexecutor ./cmd/zeroloop-executor ;;
upgrade)
  exec go test -count=1 -timeout 90s -v -run '^Test(WorkerUpgrade|WebSocketContract|WorkerDeliveryAcknowledgesMailboxWrite|WorkerRenewalDuringInboxDelivery|SlowInboxAllowsControlAndPreview|DisconnectCancelsInbox|InboxOnlyAcknowledgesStoredPrefix|ControlQueueBusy|PreviewDisconnectReleasesWaiterWithoutReplay|ExecutorChannelRecoveryWithoutWebSocket|StreamDeltaLostAck|TextDeliveryRecovery|ViewerPreviewKey|PreviewExpiryAndHandoff)$' ./pkg/transport/websocket ./internal/center/centerworker ./internal/workeragent/centerworker ./internal/noderenewal ./internal/center/centerexecutor ./internal/workeragent ./cmd/zeroloop-viewer ./internal/center ;;
capabilities)
  exec go test -count=1 -v ./internal/workeragent ./internal/workeragent/prompts -run '^Test(Capabilities|CapabilityReport|CommandContextBudget|ConversationInstructionsAndLongRunsReachBothProviders|IntentToggleAndSnapshot|EnvironmentInstructions|IntentPolicyFollowsToolAvailability)$' ;;
long)
  [ "${ZEROLOOP_LONG_EVAL:-}" = 1 ] || { echo 'Long evaluation requires ZEROLOOP_LONG_EVAL=1' >&2; exit 2; }
  exec go test -count=1 -timeout 5m -run '^Test(ThousandTurns|LongOutage)$' ./pkg/engine ;;
*) exit 2 ;;
esac
