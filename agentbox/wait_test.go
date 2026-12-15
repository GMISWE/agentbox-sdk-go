package agentbox

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

type waitStopCase struct {
	name         string
	elapsed      time.Duration
	contextErr   error
	requests     int
	blockRefresh bool
}

func TestWaitStopsPolling(t *testing.T) {
	tests := []waitStopCase{
		{"already canceled", 0, context.Canceled, 0, false},
		{"canceled", 50 * time.Millisecond, context.Canceled, 1, false},
		{"context deadline", 50 * time.Millisecond, context.DeadlineExceeded, 1, false},
		{"wait timeout", 100 * time.Millisecond, nil, 1, false},
		{"timeout after one poll interval", 2100 * time.Millisecond, nil, 2, false},
		{"timeout during refresh", 100 * time.Millisecond, nil, 1, true},
	}
	for _, resource := range []string{"sandbox", "snapshot"} {
		for _, tc := range tests {
			t.Run(resource+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					tc.check(t, resource)
				})
			})
		}
	}
}

func (tc waitStopCase) check(t *testing.T, resource string) {
	ctx := t.Context()
	var cancel context.CancelFunc
	var timeout time.Duration
	switch tc.contextErr {
	case context.Canceled:
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		if tc.elapsed == 0 {
			cancel()
		} else {
			time.AfterFunc(tc.elapsed, cancel)
		}
	case context.DeadlineExceeded:
		ctx, cancel = context.WithTimeout(ctx, tc.elapsed)
		defer cancel()
	default:
		timeout = tc.elapsed
	}

	calls := 0
	transport := func(ctx context.Context, _, _ string, _ http.Header, _ []byte) (*RawResponse, error) {
		calls++
		if tc.blockRefresh {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Second):
				t.Fatal("refresh was not canceled")
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body := `{"id":"s","task_status":"pending"}`
		if resource == "snapshot" {
			body = `{"snapshots":[{"id":"s","status":"creating"}]}`
		}
		return &RawResponse{StatusCode: http.StatusOK, Body: []byte(body)}, nil
	}
	client := newTestClient(t, "https://example.test", WithTransport(transport))
	start := time.Now()
	var err error
	var timedOut bool
	if resource == "sandbox" {
		sb := &Sandbox{client: client, Data: map[string]any{"id": "s"}}
		err = sb.WaitUntilRunning(ctx, WaitUntilRunningParams{Timeout: timeout})
		_, timedOut = err.(*SandboxWaitTimeout)
	} else {
		snap := &Snapshot{client: client, agentSlug: "demo", Data: map[string]any{"id": "s"}}
		err = snap.WaitUntilReady(ctx, WaitUntilReadyParams{Timeout: timeout})
		_, timedOut = err.(*SnapshotWaitTimeout)
	}
	if tc.contextErr != nil {
		if err != tc.contextErr {
			t.Errorf("wait returned %v, want %v", err, tc.contextErr)
		}
	} else if !timedOut {
		t.Errorf("expected %s wait timeout, got %T (%v)", resource, err, err)
	}
	if elapsed := time.Since(start); elapsed != tc.elapsed || calls != tc.requests {
		t.Errorf("wait took %s and %d requests, want %s and %d requests", elapsed, calls, tc.elapsed, tc.requests)
	}
}
