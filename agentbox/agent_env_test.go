package agentbox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestAgentEnvReturnsIndependentDefinitions(t *testing.T) {
	loaders := map[string]func(*Client) (*Agent, error){
		"get": func(c *Client) (*Agent, error) {
			return c.Agents.Get(context.Background(), "demo")
		},
		"create": func(c *Client) (*Agent, error) {
			return c.Agents.Create(context.Background(), AgentCreateParams{Title: "demo"})
		},
		"update": func(c *Client) (*Agent, error) {
			return c.Agents.Update(context.Background(), "demo", AgentUpdateFields{"title": "demo"})
		},
		"list": func(c *Client) (*Agent, error) {
			page, err := c.Agents.List(context.Background(), 1, 20)
			if err != nil {
				return nil, err
			}
			return page.Items[0], nil
		},
	}
	for source, load := range loaders {
		for _, mutation := range []string{"replace entry", "edit definition"} {
			t.Run(source+"/"+mutation, func(t *testing.T) {
				payload := `{"slug":"demo","title":"demo","env":[{"name":"MODE","value":"production","secret":false},{"name":"OTHER","value":"keep"}]}`
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if source == "list" {
						_, _ = w.Write([]byte(`{"items":[` + payload + `],"total":1}`))
					} else {
						_, _ = w.Write([]byte(payload))
					}
				}))
				defer srv.Close()
				agent, err := load(newTestClient(t, srv.URL))
				if err != nil {
					t.Fatal(err)
				}

				want := []any{
					map[string]any{"name": "MODE", "value": "production", "secret": false},
					map[string]any{"name": "OTHER", "value": "keep"},
				}
				first, second := agent.Env(), agent.Env()
				if mutation == "replace entry" {
					first[0] = nil
				} else {
					definition := first[0].(map[string]any)
					definition["value"] = "development"
					delete(definition, "secret")
				}
				for name, got := range map[string]any{
					"cached data": agent.Data["env"],
					"second copy": second,
					"later copy":  agent.Env(),
				} {
					if !reflect.DeepEqual(got, want) {
						t.Errorf("%s = %#v; want %#v", name, got, want)
					}
				}
				// A saved copy must also survive later edits to the raw payload.
				agent.Data["env"].([]any)[1].(map[string]any)["value"] = "changed"
				if !reflect.DeepEqual(second, want) || agent.Title() != "demo" {
					t.Errorf("saved copy = %#v, title = %q", second, agent.Title())
				}
			})
		}
	}
}

func TestAgentEnvPreservesEmptyValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		data map[string]any
		want []any
	}{
		{"missing", nil, nil},
		{"null", map[string]any{"env": nil}, nil},
		{"empty", map[string]any{"env": []any{}}, []any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &Agent{Data: tc.data}
			if got := agent.Env(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Env() = %#v; want %#v", got, tc.want)
			}
		})
	}
}
