package resources

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	httptransport "github.com/go-openapi/runtime/client"
	"github.com/go-openapi/strfmt"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	api_client "github.com/zededa/terraform-provider-zedcloud/v2/client"
	"github.com/zededa/terraform-provider-zedcloud/v2/client/jobs"
	zschema "github.com/zededa/terraform-provider-zedcloud/v2/schemas"
)

// fakeController is a minimal in-memory zedcloud for the app-instance routes
// the provider uses (UE-177). No controller or credentials are needed.
type fakeController struct {
	mu        sync.Mutex
	instances map[string]map[string]interface{} // by name
	jobs      map[string][]jobs.Status          // job id -> remaining statuses
	jobErr    map[string]string
	requests  []string
	nextJob   int
	// puts records the body of every update, in order (PLE-576).
	puts []map[string]interface{}
	// failUpdate makes v2 update jobs fail without applying anything.
	failUpdate string

	// failCreate makes the next v2 create job fail without creating anything.
	failCreate string
	// gatewayHTML makes every request answer 504 with an HTML page.
	gatewayHTML bool
	// failPurge makes PUT .../refresh/purge answer 500 without purging.
	failPurge bool
	// afterCreate runs right after a v2 create was accepted (ENG-3127: a test
	// presses Ctrl-C there).
	afterCreate func()
	// onJobRead runs on every job read (ENG-3127: Ctrl-C while the job runs).
	onJobRead func()
	// onInstanceRead runs on every read of an instance by name (ENG-3127:
	// Ctrl-C while the created instance is read back).
	onInstanceRead func()
	// stuckJobs keeps every job IN_PROGRESS.
	stuckJobs bool
	// hideReads makes every instance read answer 404, like an instance whose
	// create job has not produced the object yet.
	hideReads bool
}

func newFakeController() *fakeController {
	return &fakeController{
		instances: map[string]map[string]interface{}{},
		jobs:      map[string][]jobs.Status{},
		jobErr:    map[string]string{},
	}
}

func (f *fakeController) newJob(statuses ...jobs.Status) string {
	f.nextJob++
	id := fmt.Sprintf("00000000-0000-0000-0000-%012d", f.nextJob)
	f.jobs[id] = statuses
	return id
}

func (f *fakeController) byID(id string) map[string]interface{} {
	for _, inst := range f.instances {
		if inst["id"] == id {
			return inst
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func notFound(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, map[string]interface{}{
		"httpStatusCode": 404, "httpStatusMsg": "Not Found",
		"error": []map[string]string{{"details": "record not found"}},
	})
}

func (f *fakeController) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api")
	if r.URL.RawQuery != "" {
		f.requests = append(f.requests, r.Method+" "+path+"?"+r.URL.RawQuery)
	} else {
		f.requests = append(f.requests, r.Method+" "+path)
	}

	if f.gatewayHTML {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusGatewayTimeout)
		_, _ = io.WriteString(w, "<html><body><h1>504 Gateway Time-out</h1></body></html>")
		return
	}

	var body map[string]interface{}
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
	}

	switch {
	case r.Method == http.MethodPost && path == "/v2/apps/instances":
		name, _ := body["name"].(string)
		if pid, _ := body["projectId"].(string); pid == "" {
			// seine appInstCreateV2 rejects this up front; v1 derives it.
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"httpStatusCode": 400, "error": []map[string]string{{"details": "project id is empty"}},
			})
			return
		}
		if f.failCreate == name {
			job := f.newJob(jobs.StatusInProgress, jobs.StatusFailed)
			f.jobErr[job] = "app instance " + name + " already exists"
			writeJSON(w, http.StatusOK, map[string]interface{}{"objectId": job})
			return
		}
		f.instances[name] = body
		if f.afterCreate != nil {
			f.afterCreate()
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"objectId": f.newJob(jobs.StatusInProgress, jobs.StatusCompleted)})

	case r.Method == http.MethodPost && path == "/v1/apps/instances":
		name, _ := body["name"].(string)
		f.instances[name] = body
		writeJSON(w, http.StatusOK, map[string]interface{}{"objectId": body["id"]})

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/devices/id/"):
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"id": strings.TrimPrefix(path, "/v1/devices/id/"), "name": "dev", "title": "dev",
			"modelId": "m", "projectId": "proj-of-device",
		})

	case strings.HasPrefix(path, "/v1/jobs/id/"):
		parts := strings.Split(strings.TrimPrefix(path, "/v1/jobs/id/"), "/")
		statuses, ok := f.jobs[parts[0]]
		if !ok || len(parts) != 3 || parts[2] != jobs.ObjectTypeEdgeAppInstance {
			writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"httpStatusCode": 500})
			return
		}
		st := statuses[0]
		if len(statuses) > 1 && !f.stuckJobs {
			f.jobs[parts[0]] = statuses[1:]
		}
		if f.stuckJobs {
			st = jobs.StatusInProgress
		}
		if f.onJobRead != nil {
			f.onJobRead()
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"id": parts[0], "status": st, "errorDetailOfJob": f.jobErr[parts[0]],
		})

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/apps/instances/name/"):
		if f.onInstanceRead != nil {
			f.onInstanceRead()
			time.Sleep(50 * time.Millisecond) // the client sees the cancellation first
		}
		inst, ok := f.instances[strings.TrimPrefix(path, "/v1/apps/instances/name/")]
		if !ok || f.hideReads {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, inst)

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/apps/instances/id/"):
		inst := f.byID(strings.TrimPrefix(path, "/v1/apps/instances/id/"))
		if inst == nil || f.hideReads {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, inst)

	case r.Method == http.MethodPut && strings.HasPrefix(path, "/v2/apps/instances/id/"):
		id := strings.TrimPrefix(path, "/v2/apps/instances/id/")
		if body["id"] != id {
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{"httpStatusCode": 400})
			return
		}
		inst := f.byID(id)
		if inst == nil {
			notFound(w)
			return
		}
		f.puts = append(f.puts, body)
		if f.failUpdate != "" {
			job := f.newJob(jobs.StatusInProgress, jobs.StatusFailed)
			f.jobErr[job] = f.failUpdate
			writeJSON(w, http.StatusOK, map[string]interface{}{"objectId": job})
			return
		}
		applyUpdateBody(inst, body)
		writeJSON(w, http.StatusOK, map[string]interface{}{"objectId": f.newJob(jobs.StatusCompleted)})

	case r.Method == http.MethodPut && strings.HasPrefix(path, "/v1/apps/instances/id/") && strings.HasSuffix(path, "/refresh/purge"):
		// Like the real controller: each call adds one to its own counter.
		inst := f.byID(strings.TrimSuffix(strings.TrimPrefix(path, "/v1/apps/instances/id/"), "/refresh/purge"))
		if inst == nil {
			notFound(w)
			return
		}
		if f.failPurge {
			writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
				"httpStatusCode": 500, "error": []map[string]string{{"details": "purge failed"}},
			})
			return
		}
		counter := 0.0
		if p, ok := inst["purge"].(map[string]interface{}); ok {
			counter, _ = p["counter"].(float64)
		}
		inst["purge"] = map[string]interface{}{"counter": counter + 1}
		writeJSON(w, http.StatusOK, map[string]interface{}{"operationType": "OPS_TYPE_UPDATE", "operationStatus": "OPS_STATUS_COMPLETE"})

	case r.Method == http.MethodPut && strings.HasPrefix(path, "/v1/apps/instances/id/"):
		inst := f.byID(strings.TrimPrefix(path, "/v1/apps/instances/id/"))
		if inst == nil {
			notFound(w)
			return
		}
		f.puts = append(f.puts, body)
		applyUpdateBody(inst, body)
		writeJSON(w, http.StatusOK, map[string]interface{}{"objectId": inst["id"]})

	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/v2/apps/instances/id/"):
		inst := f.byID(strings.TrimPrefix(path, "/v2/apps/instances/id/"))
		if inst == nil {
			notFound(w)
			return
		}
		delete(f.instances, inst["name"].(string))
		writeJSON(w, http.StatusOK, map[string]interface{}{"objectId": f.newJob(jobs.StatusInProgress, jobs.StatusCompleted)})

	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/v1/apps/instances/id/"):
		inst := f.byID(strings.TrimPrefix(path, "/v1/apps/instances/id/"))
		if inst == nil {
			notFound(w)
			return
		}
		delete(f.instances, inst["name"].(string))
		writeJSON(w, http.StatusOK, map[string]interface{}{"objectId": inst["id"]})

	default:
		writeJSON(w, http.StatusNotImplemented, map[string]interface{}{"httpStatusCode": 501})
	}
}

// applyUpdateBody stores an update body on inst. The controller ignores purge
// in it: only PUT .../refresh/purge moves the counter (ENG-3114).
func applyUpdateBody(inst, body map[string]interface{}) {
	for k, v := range body {
		if k == "purge" {
			continue
		}
		inst[k] = v
	}
}

func (f *fakeController) requestLog() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.requests, "\n")
}

// newFakeMeta wires a ZedcloudAPI to fc the way ProviderConfigure does: the
// retrying client with checkRetry, the transport wrapper that rewrites
// non-JSON errors, https and the /api base path.
func newFakeMeta(t *testing.T, fc *fakeController, async bool) *api_client.ZedcloudAPI {
	t.Helper()
	t.Setenv("TF_INSECURE_SKIP_TLS_VERIFY", "true")
	srv := httptest.NewTLSServer(fc)
	t.Cleanup(srv.Close)

	opts := httpOptions{requestTimeout: 5 * time.Second, maxRetries: 0, retryWaitMax: 10 * time.Millisecond}
	std := getRetryClient(opts).StandardClient()
	std.Transport = NewHttpTransportWrapper(std.Transport)
	transport := httptransport.NewWithClient(strings.TrimPrefix(srv.URL, "https://"), "/api", []string{"https"}, std)

	c := api_client.New(transport, strfmt.Default)
	c.Settings = &api_client.Settings{
		AsyncWrites:        async,
		JobPollIntervalMin: time.Millisecond,
		JobPollIntervalMax: 5 * time.Millisecond,
	}
	return c
}

func newInstanceData(t *testing.T, name string) *schema.ResourceData {
	t.Helper()
	return schema.TestResourceDataRaw(t, zschema.ApplicationInstance(), map[string]interface{}{
		"name":       name,
		"title":      "title",
		"app_id":     "app-1",
		"device_id":  "dev-1",
		"project_id": "proj-1",
	})
}

func TestApplicationInstance_AsyncCreateUpdateDelete(t *testing.T) {
	fc := newFakeController()
	meta := newFakeMeta(t, fc, true)
	ctx := context.Background()
	d := newInstanceData(t, "inst-a")

	if diags := CreateApplicationInstance(ctx, d, meta); diags.HasError() {
		t.Fatalf("create: %v\n%s", diags, fc.requestLog())
	}
	sent := fc.instances["inst-a"]
	if sent == nil || sent["id"] == "" || sent["id"] != d.Id() {
		t.Fatalf("the provider must send the id it picked: sent %v, state id %q", sent["id"], d.Id())
	}
	if !strings.Contains(fc.requestLog(), "POST /v2/apps/instances") {
		t.Fatalf("expected the async route:\n%s", fc.requestLog())
	}

	if err := d.Set("title", "new title"); err != nil {
		t.Fatal(err)
	}
	if diags := UpdateApplicationInstance(ctx, d, meta); diags.HasError() {
		t.Fatalf("update: %v\n%s", diags, fc.requestLog())
	}
	if fc.instances["inst-a"]["title"] != "new title" {
		t.Fatalf("update not applied: %v", fc.instances["inst-a"]["title"])
	}

	if diags := DeleteApplicationInstance(ctx, d, meta); diags.HasError() {
		t.Fatalf("delete: %v\n%s", diags, fc.requestLog())
	}
	if d.Id() != "" || len(fc.instances) != 0 {
		t.Fatalf("delete: id %q, instances %v", d.Id(), fc.instances)
	}
}

func TestApplicationInstance_AsyncCreateResolvesProjectFromDevice(t *testing.T) {
	fc := newFakeController()
	meta := newFakeMeta(t, fc, true)
	d := schema.TestResourceDataRaw(t, zschema.ApplicationInstance(), map[string]interface{}{
		"name": "no-project", "title": "t", "app_id": "app-1", "device_id": "dev-1",
	})

	if diags := CreateApplicationInstance(context.Background(), d, meta); diags.HasError() {
		t.Fatalf("create: %v\n%s", diags, fc.requestLog())
	}
	if got := fc.instances["no-project"]["projectId"]; got != "proj-of-device" {
		t.Fatalf("projectId sent = %v, want the device's project", got)
	}
}

func TestApplicationInstance_ProjectLookupIsSharedPerDevice(t *testing.T) {
	fc := newFakeController()
	meta := newFakeMeta(t, fc, true)
	const n = 40
	var wg sync.WaitGroup
	errs := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			d := schema.TestResourceDataRaw(t, zschema.ApplicationInstance(), map[string]interface{}{
				"name": fmt.Sprintf("shared-%d", i), "title": "t", "app_id": "app-1", "device_id": "dev-shared",
			})
			if diags := CreateApplicationInstance(context.Background(), d, meta); diags.HasError() {
				errs <- fmt.Sprint(diags)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	if got := strings.Count(fc.requestLog(), "GET /v1/devices/id/dev-shared"); got != 1 {
		t.Fatalf("device read %d times for %d creates, want 1", got, n)
	}
}

func TestApplicationInstance_AsyncCreateJobFailed(t *testing.T) {
	fc := newFakeController()
	fc.failCreate = "inst-dup"
	meta := newFakeMeta(t, fc, true)
	d := newInstanceData(t, "inst-dup")

	diags := CreateApplicationInstance(context.Background(), d, meta)
	if !diags.HasError() || !strings.Contains(fmt.Sprint(diags), "already exists") {
		t.Fatalf("diags = %v, want the job's error", diags)
	}
	if d.Id() != "" {
		t.Fatalf("nothing was created, so the id must be cleared, got %q", d.Id())
	}
}

func TestApplicationInstance_SyncCreate(t *testing.T) {
	fc := newFakeController()
	meta := newFakeMeta(t, fc, false)
	d := newInstanceData(t, "inst-sync")

	if diags := CreateApplicationInstance(context.Background(), d, meta); diags.HasError() {
		t.Fatalf("create: %v\n%s", diags, fc.requestLog())
	}
	log := fc.requestLog()
	if !strings.Contains(log, "POST /v1/apps/instances") || strings.Contains(log, "/v2/") || strings.Contains(log, "/jobs/") {
		t.Fatalf("expected only the sync route:\n%s", log)
	}
	if d.Id() == "" || fc.instances["inst-sync"]["id"] != d.Id() {
		t.Fatalf("state id %q, sent %v", d.Id(), fc.instances["inst-sync"]["id"])
	}
}

func TestApplicationInstance_RefreshRemovesMissing(t *testing.T) {
	fc := newFakeController()
	meta := newFakeMeta(t, fc, true)
	d := newInstanceData(t, "gone")
	d.SetId("11111111-1111-1111-1111-111111111111")

	if diags := resourceReadApplicationInstance(context.Background(), d, meta); diags.HasError() {
		t.Fatalf("refresh of a missing instance must not fail: %v", diags)
	}
	if d.Id() != "" {
		t.Fatalf("id = %q, want it removed from state", d.Id())
	}
}

func TestApplicationInstance_DataSourceErrorsOnMissing(t *testing.T) {
	fc := newFakeController()
	meta := newFakeMeta(t, fc, true)
	d := newInstanceData(t, "gone")

	if diags := ReadApplicationInstance(context.Background(), d, meta); !diags.HasError() {
		t.Fatal("the data source must fail for a missing instance")
	}
}

func TestApplicationInstance_DeleteMissingIsSuccess(t *testing.T) {
	fc := newFakeController()
	meta := newFakeMeta(t, fc, true)
	d := newInstanceData(t, "gone")
	d.SetId("11111111-1111-1111-1111-111111111111")

	if diags := DeleteApplicationInstance(context.Background(), d, meta); diags.HasError() {
		t.Fatalf("delete: %v", diags)
	}
	if d.Id() != "" {
		t.Fatalf("id = %q", d.Id())
	}
}

func TestApplicationInstance_ReadAfterWriteRetriesNotFound(t *testing.T) {
	old := readAfterWriteTimeout
	readAfterWriteTimeout = 3 * time.Second
	t.Cleanup(func() { readAfterWriteTimeout = old })

	fc := newFakeController()
	meta := newFakeMeta(t, fc, true)
	d := newInstanceData(t, "late")
	d.SetId("22222222-2222-2222-2222-222222222222")

	// The instance becomes readable a moment after the write.
	go func() {
		time.Sleep(300 * time.Millisecond)
		fc.mu.Lock()
		fc.instances["late"] = map[string]interface{}{"id": d.Id(), "name": "late", "title": "t", "appId": "a", "deviceId": "d", "projectId": "p"}
		fc.mu.Unlock()
	}()

	if diags := readApplicationInstanceAfterWrite(context.Background(), d, meta); diags.HasError() {
		t.Fatalf("read after write: %v", diags)
	}
	if d.Id() != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("id = %q", d.Id())
	}
}

func TestApplicationInstance_ReadAfterWriteRejectsOtherID(t *testing.T) {
	fc := newFakeController()
	fc.instances["taken"] = map[string]interface{}{"id": "33333333-3333-3333-3333-333333333333", "name": "taken"}
	meta := newFakeMeta(t, fc, true)
	d := newInstanceData(t, "taken")
	d.SetId("44444444-4444-4444-4444-444444444444")

	diags := readApplicationInstanceAfterWrite(context.Background(), d, meta)
	if !diags.HasError() || !strings.Contains(fmt.Sprint(diags), "terraform import") {
		t.Fatalf("diags = %v", diags)
	}
	if d.Id() != "44444444-4444-4444-4444-444444444444" {
		t.Fatalf("read after write must never change or drop the id, got %q", d.Id())
	}
}

func TestApplicationInstance_GatewayHTMLErrorIsReported(t *testing.T) {
	fc := newFakeController()
	fc.gatewayHTML = true
	meta := newFakeMeta(t, fc, false)
	d := newInstanceData(t, "x")
	d.SetId("55555555-5555-5555-5555-555555555555")

	diags := resourceReadApplicationInstance(context.Background(), d, meta)
	msg := fmt.Sprint(diags)
	if !diags.HasError() || strings.Contains(msg, "invalid character") || !strings.Contains(msg, "504") {
		t.Fatalf("diags = %s, want the HTTP 504 status, not a JSON decode error", msg)
	}
}

func TestNewAppInstanceID_IsUUIDv4(t *testing.T) {
	re := regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$")
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id, err := newAppInstanceID()
		if err != nil || !re.MatchString(id) || seen[id] {
			t.Fatalf("id %q (err %v) is not a fresh UUID v4", id, err)
		}
		seen[id] = true
	}
}

func TestApplicationInstanceSchema_ServerFilledBlocksAreComputed(t *testing.T) {
	s := zschema.ApplicationInstance()
	for _, k := range []string{"logs", "manifest_info", "vminfo", "tags"} {
		if !s[k].Optional || !s[k].Computed {
			t.Errorf("%s: Optional=%v Computed=%v, want both (UE-177 perpetual diff)", k, s[k].Optional, s[k].Computed)
		}
	}
}

func TestApplicationInstanceResource_Timeouts(t *testing.T) {
	r := ApplicationInstanceResource()
	if r.Timeouts == nil || r.Timeouts.Create == nil || *r.Timeouts.Create != appInstanceWriteTimeout {
		t.Fatalf("timeouts = %+v", r.Timeouts)
	}
	if ApplicationResource().Timeouts == nil {
		t.Fatal("zedcloud_application has no timeouts")
	}
}

// ENG-3127: Ctrl-C during a bulk create. Terraform cancels the context; the
// instance exists on the controller and must stay in state, not tainted, so
// the next apply does not destroy and re-create it. Two moments matter: the
// create request is in flight, or the create job is running.
func TestApplicationInstance_InterruptedCreateKeepsInstanceInState(t *testing.T) {
	for _, when := range []string{"request in flight", "job running"} {
		t.Run(when, func(t *testing.T) {
			fc := newFakeController()
			meta := newFakeMeta(t, fc, true)
			ctx, ctrlC := context.WithCancel(context.Background())
			defer ctrlC()
			if when == "request in flight" {
				fc.afterCreate = ctrlC
			} else {
				fc.stuckJobs = true
				fc.onJobRead = ctrlC
			}
			d := newInstanceData(t, "inst-ctrlc")

			diags := CreateApplicationInstance(ctx, d, meta)

			if diags.HasError() {
				t.Fatalf("an error would taint the instance and the next apply would replace it: %v", diags)
			}
			if want := fc.instances["inst-ctrlc"]["id"]; d.Id() == "" || d.Id() != want {
				t.Fatalf("state id %q, controller id %v", d.Id(), want)
			}
			if got := d.Get("name"); got != "inst-ctrlc" {
				t.Errorf("state must hold the instance that was read back, name = %v", got)
			}
			if len(diags) != 1 || diags[0].Severity != diag.Warning || !strings.Contains(fmt.Sprint(diags), "interrupted") {
				t.Errorf("want one warning that says what happened, got %v", diags)
			}
			if strings.Contains(fmt.Sprint(diags), "did not finish within") {
				t.Errorf("the interrupt must not be reported as a timeout: %v", diags)
			}
		})
	}
}

// ENG-3127 (reopened by Systest, ROB-N04): with many creates in flight one
// instance is not readable within the short read-back after Ctrl-C. It must
// still not be tainted, or the next plan replaces it. Its id stays in state
// with a warning; the next refresh adopts it or, when it does not exist,
// plans a plain create.
func TestApplicationInstance_InterruptedCreateNotYetReadableIsNotTainted(t *testing.T) {
	old := interruptReadTimeout
	interruptReadTimeout = 100 * time.Millisecond
	defer func() { interruptReadTimeout = old }()

	for _, when := range []string{"request in flight", "job running"} {
		t.Run(when, func(t *testing.T) {
			fc := newFakeController()
			meta := newFakeMeta(t, fc, true)
			ctx, ctrlC := context.WithCancel(context.Background())
			defer ctrlC()
			if when == "request in flight" {
				fc.afterCreate = func() { fc.hideReads = true; ctrlC() }
			} else {
				fc.stuckJobs = true
				fc.hideReads = true
				fc.onJobRead = ctrlC
			}
			d := newInstanceData(t, "inst-ctrlc2")

			diags := CreateApplicationInstance(ctx, d, meta)

			if diags.HasError() {
				t.Fatalf("an error taints the instance and the next plan replaces it: %v", diags)
			}
			if d.Id() == "" {
				t.Fatal("the id must stay in state so the next refresh can adopt the instance")
			}
			got := fmt.Sprint(diags)
			if len(diags) != 1 || diags[0].Severity != diag.Warning ||
				!strings.Contains(got, "interrupt") || !strings.Contains(got, "not tainted") || strings.Contains(got, "did not finish within") {
				t.Errorf("want one warning that says what happened, got %s", got)
			}
		})
	}
}

// ENG-3127, found on the hummingbird cluster: Ctrl-C arrives right after the
// create job completed, before the final read of the instance. That read fails
// with "context canceled"; returning it tainted the instance and the next plan
// replaced it.
func TestApplicationInstance_InterruptedAfterJobCompletedKeepsInstanceInState(t *testing.T) {
	fc := newFakeController()
	meta := newFakeMeta(t, fc, true)
	ctx, ctrlC := context.WithCancel(context.Background())
	defer ctrlC()
	fc.onInstanceRead = ctrlC // the interrupt hits the read of the created instance
	d := newInstanceData(t, "inst-ctrlc3")

	diags := CreateApplicationInstance(ctx, d, meta)

	if diags.HasError() {
		t.Fatalf("an error taints the instance and the next plan replaces it: %v", diags)
	}
	if want := fc.instances["inst-ctrlc3"]["id"]; d.Id() == "" || d.Id() != want {
		t.Fatalf("state id %q, controller id %v", d.Id(), want)
	}
}

// After the interrupt, the refresh of an instance that was never created drops
// it from state, so the plan is a create and not a replacement.
func TestApplicationInstance_RefreshDropsInterruptedInstanceThatDoesNotExist(t *testing.T) {
	fc := newFakeController()
	meta := newFakeMeta(t, fc, true)
	d := newInstanceData(t, "never-created")
	d.SetId("66666666-6666-4666-8666-666666666666")

	if diags := resourceReadApplicationInstance(context.Background(), d, meta); diags.HasError() {
		t.Fatalf("refresh: %v", diags)
	}
	if d.Id() != "" {
		t.Fatalf("id = %q, want the resource removed from state", d.Id())
	}
}

// A real timeout stays an error and tainted, as designed (UE-177), but the
// message no longer promises that a re-run picks up the result: the next apply
// replaces the instance.
func TestApplicationInstance_CreateTimeoutSaysItTaints(t *testing.T) {
	fc := newFakeController()
	fc.stuckJobs = true
	meta := newFakeMeta(t, fc, true)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	d := newInstanceData(t, "inst-slow")

	diags := CreateApplicationInstance(ctx, d, meta)

	got := fmt.Sprint(diags)
	if !diags.HasError() || d.Id() == "" {
		t.Fatalf("want an error with the id kept, got id %q, diags %v", d.Id(), diags)
	}
	if !strings.Contains(got, "did not finish within") || !strings.Contains(got, "tainted") || strings.Contains(got, "re-run terraform apply to pick up") {
		t.Errorf("message = %s", got)
	}
}
