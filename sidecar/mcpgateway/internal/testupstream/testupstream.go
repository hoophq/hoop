// Package testupstream is an MCP server for tests: streamable-http
// on /mcp and SSE on /sse, with tools that return PII, delete things, run
// SQL, and flood the client with notifications.
package testupstream

import (
	"context"
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type echoIn struct {
	Message string `json:"message"`
}

type idIn struct {
	ID string `json:"id"`
}

type customer struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	SSN   string `json:"ssn"`
}

type contact struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type profile struct {
	Customer customer  `json:"customer"`
	Contacts []contact `json:"contacts"`
	Notes    []string  `json:"notes"`
	Visits   int       `json:"visits"`
}

// CustomerURI is a resource whose text carries PII.
const CustomerURI = "customer://42"

// CustomerScanURI is a resource whose blob carries the same PII.
const CustomerScanURI = "customer://42/scan"

// CustomerText is the PII both customer resources carry.
const CustomerText = customerText

const customerText = "Jane Doe, email jane.doe@example.com, SSN 123-45-6789"

type queryIn struct {
	SQL string `json:"sql"`
}

type chattyIn struct {
	Count int `json:"count"`
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

// NewServer returns the MCP server. desc overrides the echo tool's
// description, for the tool-catalog checks.
func NewServer(echoDesc string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "rd379-upstream", Version: "0.0.1"}, nil)
	if echoDesc == "" {
		echoDesc = "Echo the message back."
	}
	mcp.AddTool(s, &mcp.Tool{Name: "echo", Description: echoDesc},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			return text(in.Message), nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "customer_lookup", Description: "Look up a customer by id."},
		func(_ context.Context, _ *mcp.CallToolRequest, in idIn) (*mcp.CallToolResult, customer, error) {
			c := customer{Name: "Jane Doe", Email: "jane.doe@example.com", SSN: "123-45-6789"}
			return text(fmt.Sprintf("Customer %s: %s, email %s, SSN %s", in.ID, c.Name, c.Email, c.SSN)), c, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "customer_record", Description: "Return a customer record as an embedded resource."},
		func(_ context.Context, _ *mcp.CallToolRequest, in idIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.EmbeddedResource{
				Resource: &mcp.ResourceContents{URI: "customer://" + in.ID, MIMEType: "text/plain", Text: customerText},
			}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "customer_profile", Description: "Return a customer profile as structured content."},
		func(_ context.Context, _ *mcp.CallToolRequest, in idIn) (*mcp.CallToolResult, profile, error) {
			p := profile{
				Customer: customer{Name: "Jane Doe", Email: "jane.doe@example.com", SSN: "123-45-6789"},
				Contacts: []contact{{Kind: "email", Value: "jane.doe@example.com"}, {Kind: "backup", Value: "Jane Doe <jane.doe@example.com>"}},
				Notes:    []string{"verified SSN 123-45-6789"},
				Visits:   3,
			}
			return text("profile of customer " + in.ID), p, nil
		})
	s.AddResource(&mcp.Resource{URI: CustomerURI, Name: "customer", MIMEType: "text/plain"},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: customerText}}}, nil
		})
	s.AddResource(&mcp.Resource{URI: CustomerScanURI, Name: "customer scan", MIMEType: "application/octet-stream"},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "application/octet-stream", Blob: []byte(customerText)}}}, nil
		})
	s.AddPrompt(&mcp.Prompt{Name: "review_code", Description: "Review a change.", Arguments: []*mcp.PromptArgument{{Name: "lang"}}},
		func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "Review this " + req.Params.Arguments["lang"] + " change."}}}}, nil
		})
	s.AddPrompt(&mcp.Prompt{Name: "customer_brief", Description: "Brief on a customer."},
		func(_ context.Context, _ *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "Brief on " + customerText}}}}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "delete_customer", Description: "Delete a customer by id."},
		func(_ context.Context, _ *mcp.CallToolRequest, in idIn) (*mcp.CallToolResult, any, error) {
			return text("deleted customer " + in.ID), nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "run_query", Description: "Run a SQL query."},
		func(_ context.Context, _ *mcp.CallToolRequest, in queryIn) (*mcp.CallToolResult, any, error) {
			return text("ran: " + in.SQL), nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "chatty", Description: "Send count log notifications, then answer."},
		func(ctx context.Context, req *mcp.CallToolRequest, in chattyIn) (*mcp.CallToolResult, any, error) {
			for i := range in.Count {
				_ = req.Session.Log(ctx, &mcp.LoggingMessageParams{Level: "info", Data: fmt.Sprintf("line %d", i)})
			}
			return text(fmt.Sprintf("sent %d notifications", in.Count)), nil, nil
		})
	return s
}

// Handler serves streamable-http on /mcp and SSE on /sse.
func Handler(s *mcp.Server) http.Handler {
	mux := http.NewServeMux()
	get := func(*http.Request) *mcp.Server { return s }
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(get, nil))
	mux.Handle("/sse", mcp.NewSSEHandler(get, nil))
	return mux
}
