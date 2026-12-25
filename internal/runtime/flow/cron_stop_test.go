package flow

import (
	"testing"

	"github.com/heron-ai/heron-engine/internal/storage"
)

func TestStopWaitsForCronSchedulerLoop(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)
	rt.SetCronRoot(t.TempDir())

	rt.StartCronSchedulerAsync()
	rt.Stop()

	select {
	case <-rt.cronDone:
	default:
		t.Fatal("Stop must not return while the cron scheduler goroutine can still write to the workspace")
	}
}
