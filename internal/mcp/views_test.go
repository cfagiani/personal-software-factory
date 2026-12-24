package mcp

import (
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// appsCaps builds client capabilities advertising the MCP Apps extension
// with the given settings object (nil advertises it without settings).
func appsCaps(settings any) *sdk.ClientCapabilities {
	return &sdk.ClientCapabilities{
		Extensions: map[string]any{uiExtensionID: settings},
	}
}

// TestClientSupportsApps pins the capability check the show_* tools use to
// decide between the UI-only and the Markdown presentation. It mirrors the
// official ext-apps getUiCapability check: the io.modelcontextprotocol/ui
// extension must be advertised, and when the host lists mimeTypes, our
// resource media type must be among them.
func TestClientSupportsApps(t *testing.T) {
	const ours = "text/html;profile=mcp-app"
	tests := []struct {
		name string
		caps *sdk.ClientCapabilities
		want bool
	}{
		{"nil capabilities", nil, false},
		{"no extensions", &sdk.ClientCapabilities{}, false},
		{"unrelated extension", &sdk.ClientCapabilities{
			Extensions: map[string]any{"io.modelcontextprotocol/other": map[string]any{}},
		}, false},
		{"advertised with nil settings", appsCaps(nil), true},
		{"advertised with empty settings", appsCaps(map[string]any{}), true},
		{"advertised with unrelated settings", appsCaps(map[string]any{"theme": "dark"}), true},
		{"matching mime type (wire shape)", appsCaps(map[string]any{
			"mimeTypes": []any{ours},
		}), true},
		{"matching mime type among others", appsCaps(map[string]any{
			"mimeTypes": []any{"text/plain", ours},
		}), true},
		{"matching mime type (in-process shape)", appsCaps(map[string]any{
			"mimeTypes": []string{ours},
		}), true},
		{"foreign mime types only", appsCaps(map[string]any{
			"mimeTypes": []any{"application/vnd.example;profile=other"},
		}), false},
		{"empty mime type list", appsCaps(map[string]any{
			"mimeTypes": []any{},
		}), false},
		{"mime types of the wrong shape", appsCaps(map[string]any{
			"mimeTypes": ours,
		}), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := clientSupportsApps(tc.caps); got != tc.want {
				t.Errorf("clientSupportsApps(%+v) = %v, want %v", tc.caps, got, tc.want)
			}
		})
	}
}

// TestHostSupportsAppsNilRequest: a missing request or session (a client
// that never completed initialize) must fall back to the Markdown text
// presentation instead of panicking.
func TestHostSupportsAppsNilRequest(t *testing.T) {
	if hostSupportsApps(nil) {
		t.Error("hostSupportsApps(nil) = true, want false")
	}
	if hostSupportsApps(&sdk.CallToolRequest{}) {
		t.Error("hostSupportsApps(session-less request) = true, want false")
	}
}
