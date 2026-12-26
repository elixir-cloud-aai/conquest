package main

import (
	"time"

	"github.com/anuragxxd/conquest/internal/dispatcher"
)

// taskSubmitTimeout bounds every TES task submission, by the dispatcher and
// without one alike.
var taskSubmitTimeout = dispatcher.DefaultConfig().SubmitTimeout

// taskSubmitWindow is how long the storage gateway accepts a submission
// attempt's capabilities before a backend is recorded (internal/storagegw):
// a submission plus a minute to record its backend.
var taskSubmitWindow = taskSubmitTimeout + time.Minute
