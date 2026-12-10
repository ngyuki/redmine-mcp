// redmine-mcp は Redmine REST API を呼び出す MCP サーバーです。
// API キーはこのプロセスの中だけで保持し、エージェントには渡しません。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxBodySize = 1 << 20 // 1MB
)

type readArgs struct {
	Path  string            `json:"path" jsonschema:"API path such as /issues/123.json, or a full URL on the Redmine host"`
	Query map[string]string `json:"query,omitempty" jsonschema:"query parameters such as {\"status_id\":\"open\",\"assigned_to_id\":\"me\"}"`
}

type writeArgs struct {
	Path  string            `json:"path" jsonschema:"API path such as /issues/123.json, or a full URL on the Redmine host"`
	Query map[string]string `json:"query,omitempty" jsonschema:"query parameters"`
	Body  map[string]any    `json:"body,omitempty" jsonschema:"JSON request body such as {\"issue\":{\"notes\":\"comment\"}}"`
}

// buildURL は path と query から URL を作ります。Redmine 以外のホストは拒否します。
func buildURL(base *url.URL, path string, query map[string]string) (*url.URL, error) {
	var u *url.URL
	switch {
	case strings.HasPrefix(path, "http://"), strings.HasPrefix(path, "https://"):
		p, err := url.Parse(path)
		if err != nil {
			return nil, err
		}
		if p.Scheme != base.Scheme || p.Host != base.Host {
			return nil, fmt.Errorf("URL must be on %s://%s", base.Scheme, base.Host)
		}
		u = p
	case strings.HasPrefix(path, "/"):
		p, err := url.Parse(path)
		if err != nil {
			return nil, err
		}
		u = base.ResolveReference(p)
	default:
		return nil, errors.New("path must start with / or be a full URL")
	}
	q := u.Query()
	for k, v := range query {
		q.Add(k, v)
	}
	u.RawQuery = q.Encode()
	return u, nil
}

// loadAPIKey は REDMINE_APIKEY_FILE のファイル、または REDMINE_APIKEY から API キーを得ます。
func loadAPIKey() (string, error) {
	file := os.Getenv("REDMINE_APIKEY_FILE")
	key := os.Getenv("REDMINE_APIKEY")
	switch {
	case file != "" && key != "":
		return "", errors.New("set only one of REDMINE_APIKEY and REDMINE_APIKEY_FILE")
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		key = strings.TrimSpace(string(b))
		if key == "" {
			return "", fmt.Errorf("REDMINE_APIKEY_FILE %s is empty", file)
		}
		return key, nil
	case key != "":
		return key, nil
	default:
		return "", errors.New("REDMINE_APIKEY or REDMINE_APIKEY_FILE must be set")
	}
}

func main() {
	log.SetFlags(0)

	apiKey, err := loadAPIKey()
	if err != nil {
		log.Fatal(err)
	}
	base, err := url.Parse(os.Getenv("REDMINE_BASEURL"))
	if err != nil {
		log.Fatal(err)
	}
	if base.Scheme == "" || base.Host == "" {
		log.Fatal("REDMINE_BASEURL must be set to a URL such as https://redmine.example.com")
	}

	client := &http.Client{
		Timeout: 30 * time.Second,
		// Go はリダイレクト先が別ホストでもカスタムヘッダーを外さないので、リダイレクトは追わない
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	call := func(ctx context.Context, method, path string, query map[string]string, body map[string]any) (*mcp.CallToolResult, any, error) {
		u, err := buildURL(base, path, query)
		if err != nil {
			return nil, nil, err
		}
		var reqBody io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				return nil, nil, err
			}
			reqBody = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), reqBody)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("X-Redmine-API-Key", apiKey)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()

		b, err := io.ReadAll(io.LimitReader(resp.Body, maxBodySize+1))
		if err != nil {
			return nil, nil, err
		}
		text := string(b)
		if len(b) > maxBodySize {
			text = string(b[:maxBodySize]) + "\n...(truncated)"
		}
		if text == "" {
			text = "HTTP " + resp.Status
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("HTTP %s\n%s", resp.Status, text)}},
			}, nil, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
	}

	desc := func(method string) string {
		return fmt.Sprintf("Send a %s request to the Redmine REST API (%s) and return the response body.", method, base.Host)
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "redmine", Version: "0.2.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "redmine_get",
		Description: desc("GET"),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args readArgs) (*mcp.CallToolResult, any, error) {
		return call(ctx, http.MethodGet, args.Path, args.Query, nil)
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "redmine_post",
		Description: desc("POST"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args writeArgs) (*mcp.CallToolResult, any, error) {
		return call(ctx, http.MethodPost, args.Path, args.Query, args.Body)
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "redmine_put",
		Description: desc("PUT"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args writeArgs) (*mcp.CallToolResult, any, error) {
		return call(ctx, http.MethodPut, args.Path, args.Query, args.Body)
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "redmine_delete",
		Description: desc("DELETE"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args readArgs) (*mcp.CallToolResult, any, error) {
		return call(ctx, http.MethodDelete, args.Path, args.Query, nil)
	})

	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
