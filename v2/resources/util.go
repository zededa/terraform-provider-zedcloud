package resources

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/zededa/terraform-provider-zedcloud/v2/models"
)

// isStatusNotFound reports whether err represents an HTTP 404 from the
// zedcloud API. It recognises both the typed swagger NotFound responses
// (which implement Code() int) and the string-wrapped error emitted by
// retryablehttp after it gives up retrying a 404. Used by Delete
// handlers so a missing resource is treated as success, making deletes
// idempotent against cascading server-side cleanup, and by the IAM Read
// handlers so that an object deleted out of band is planned for re-creation
// instead of failing the refresh (NFR-165 §3.3).
func isStatusNotFound(err error) bool {
	if err == nil {
		return false
	}
	type statusCoder interface {
		Code() int
	}
	if sc, ok := err.(statusCoder); ok && sc.Code() == http.StatusNotFound {
		return true
	}
	return strings.Contains(err.Error(), "404 Not Found")
}

// objectIDPattern matches a zedcloud system-assigned object ID. The swagger
// definitions pin it for every IAM object: `[0-9A-Za-z_=-]{28}`.
var objectIDPattern = regexp.MustCompile(`^[0-9A-Za-z_=-]{28}$`)

// looksLikeObjectID reports whether raw is a system-assigned object ID rather
// than a user-chosen name.
//
// NFR-165 §4.1: `terraform import` takes a single opaque string, and operators
// know usernames and role names, not 28-character IDs. Every IAM object has a
// by-name read endpoint, so the import ID may be either — this is how the two
// are told apart. An ID always wins: names are emails or contain characters
// outside the ID alphabet, so a collision is not reachable in practice, and
// the documented rule is "ID first".
func looksLikeObjectID(raw string) bool {
	return objectIDPattern.MatchString(raw)
}

// HTLogger is a logger which satisfies the go-openapi/runtime/logger.Logger
// interface using go stdlib "log". It appends a prefix to each message to make
// them compatible with what TF expects for legacy logging
// (see https://developer.hashicorp.com/terraform/plugin/log/writing#legacy-logging).
type HTLogger struct{}

// Printf just prints a log message. The TF "logging level" is hardcoded to
// "DEBUG" since it's expected that this will only be used in the
// go-openapi/runtime to log HTTP transport debugging info.
func (l HTLogger) Printf(format string, args ...interface{}) {
	log.Printf("[DEBUG] HTTP transport: "+format, args...)
}

// Debugf prints a log message the same way as Printf does. The TF "logging
// level" is hardcoded to "DEBUG" since it's expected that this will only
// be used in the go-openapi/runtime to log HTTP transport debugging info.
func (l HTLogger) Debugf(format string, args ...interface{}) {
	log.Printf("[DEBUG] HTTP transport: "+format, args...)
}

// envVarIsEnabled checks if an environment variable is set to a value of
// `yes` or `true` (case insensitive).
func envVarIsEnabled(key string) bool {
	val := strings.TrimSpace(os.Getenv(key))

	return len(val) > 0 && (strings.EqualFold(val, "true") || strings.EqualFold(val, "yes"))
}

// ZsrvResponder interface can be satistied by any API reponse struct that
// contains a models.ZsrvResponse and thus we can use that to extract additional
// information about the response (for example any error reasons send by the
// Zedcloud API).
type ZsrvResponder interface {
	GetPayload() *models.ZsrvResponse
	String() string
}

// ZsrvResponderToDiags checks if x satisfies the `ZsrvResponder` interface
// and maps any error reasons from the response to TF `Diagnostic`s.
func ZsrvResponderToDiags(intf interface{}) (diag.Diagnostics, bool) {
	diags := diag.Diagnostics{}

	responder, ok := intf.(ZsrvResponder)
	if !ok {
		return diags, false
	}

	payload := responder.GetPayload()
	if payload != nil {
		if payload.HTTPStatusCode != 0 {
			diags = append(diags, diag.Errorf("Zedcloud API call returned HTTP status code: %d", payload.HTTPStatusCode)...)
		}

		if len(payload.HTTPStatusMsg) > 0 {
			diags = append(diags, diag.Errorf("%s", payload.HTTPStatusMsg)...)
		}

		for _, w := range payload.Error {
			if w != nil && len(w.Details) > 0 {
				diags = append(diags, diag.Errorf("%s", w.Details)...)
			}
		}
	}

	if len(diags) == 0 {
		diags = append(diags, diag.Errorf("%s", responder.String())...)
	}

	return diags, true
}

// isVersionMismatch reports whether a zedcloud API error is the optimistic-lock
// rejection (HTTP 409 "Version mismatch").
func isVersionMismatch(err interface{}) bool {
	responder, ok := err.(ZsrvResponder)
	if !ok {
		return false
	}
	payload := responder.GetPayload()
	if payload == nil {
		return false
	}
	if payload.HTTPStatusCode == http.StatusConflict {
		return true
	}
	if strings.Contains(strings.ToLower(payload.HTTPStatusMsg), "version mismatch") {
		return true
	}
	for _, e := range payload.Error {
		if e != nil && strings.Contains(strings.ToLower(e.Details), "version mismatch") {
			return true
		}
	}
	return false
}

// versionMismatchDiag explains a 409 "Version mismatch" in terms of what the
// user can act on. The raw API message does not say that the cause is usually
// another change to a related object, which sends people hunting for a problem
// in the resource that reported it (ENG-2764).
func versionMismatchDiag(kind string) diag.Diagnostic {
	return diag.Diagnostic{
		Severity: diag.Error,
		Summary:  fmt.Sprintf("%s was modified concurrently (HTTP 409 Version mismatch)", kind),
		Detail: "The controller rejected the update because the object's version changed after Terraform read it. " +
			"This usually means that another resource in the same apply updated a related object at the same time " +
			"(for example an edge node cluster and one of its member nodes), or that the object was changed outside " +
			"Terraform. Run terraform apply again. If it keeps happening, check the plan for unexpected changes to " +
			"the related cluster or node, such as attributes planned to change on every apply.",
	}
}
