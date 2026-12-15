package agentbox

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

func TestCreateAndLaunchOptionalFields(t *testing.T) {
	var request []byte
	transport := func(_ context.Context, _, _ string, _ http.Header, body []byte) (*RawResponse, error) {
		request = body
		return &RawResponse{StatusCode: http.StatusOK, Body: []byte(`{}`)}, nil
	}
	client := newTestClient(t, "https://example.test", WithTransport(transport))
	checkBody := func(err error, want map[string]any) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(request, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("request body = %s, want %v", request, want)
		}
	}

	ctx := context.Background()
	_, err := client.Agents.Create(ctx, AgentCreateParams{Title: "demo"})
	checkBody(err, map[string]any{"title": "demo"})

	_, err = client.Sandboxes.Launch(ctx, "demo", LaunchParams{SnapshotID: "snap-1"})
	checkBody(err, map[string]any{"snapshot_id": "snap-1"})

	publicIP := false
	_, err = client.Agents.Create(ctx, AgentCreateParams{
		Title: "demo", Runtime: "sandbox", Idc: "dc-1", InstanceType: "small",
		ImageURL: "example/image", AssignPublicIP: &publicIP, Env: []map[string]any{},
	})
	checkBody(err, map[string]any{
		"title": "demo", "runtime": "sandbox", "idc": "dc-1", "instance_type": "small",
		"image_url": "example/image", "assign_public_ip": false, "env": []any{}, "deployment_type": "gmi-ce",
	})

	_, err = client.Sandboxes.Launch(ctx, "demo", LaunchParams{
		IdcName: "dc-1", InstanceType: "small", AssignPublicIP: &publicIP,
	})
	checkBody(err, map[string]any{"idc_name": "dc-1", "instance_type": "small", "assign_public_ip": false})
}
