package resources

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/davecgh/go-spew/spew"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	api_client "github.com/zededa/terraform-provider-zedcloud/v2/client"
	config "github.com/zededa/terraform-provider-zedcloud/v2/client/application_instance"
	clustercfg "github.com/zededa/terraform-provider-zedcloud/v2/client/cluster"
	"github.com/zededa/terraform-provider-zedcloud/v2/client/jobs"
	nodecfg "github.com/zededa/terraform-provider-zedcloud/v2/client/node"
	"github.com/zededa/terraform-provider-zedcloud/v2/models"
	zschema "github.com/zededa/terraform-provider-zedcloud/v2/schemas"
)

// Default timeouts for zedcloud_application_instance. At high parallelism a
// single device's instance writes queue on the controller, so creates and
// updates can take minutes (ENG-3015, UE-177).
const (
	appInstanceWriteTimeout = 20 * time.Minute
	appInstanceReadTimeout  = 5 * time.Minute
)

// readAfterWriteTimeout bounds how long Create and Update wait for the
// instance they just wrote to become readable.
var readAfterWriteTimeout = 2 * time.Minute

func ApplicationInstanceResource() *schema.Resource {
	return &schema.Resource{
		CreateContext: CreateApplicationInstance,
		ReadContext:   resourceReadApplicationInstance,
		UpdateContext: UpdateApplicationInstance,
		DeleteContext: DeleteApplicationInstance,
		CustomizeDiff: applicationInstanceCustomizeDiff,
		Schema:        zschema.ApplicationInstanceResourceSchema(),
		Importer: &schema.ResourceImporter{
			StateContext: schema.ImportStatePassthroughContext,
		},
		Timeouts: &schema.ResourceTimeout{
			Create:  schema.DefaultTimeout(appInstanceWriteTimeout),
			Read:    schema.DefaultTimeout(appInstanceReadTimeout),
			Update:  schema.DefaultTimeout(appInstanceWriteTimeout),
			Delete:  schema.DefaultTimeout(appInstanceWriteTimeout),
			Default: schema.DefaultTimeout(appInstanceWriteTimeout),
		},
	}
}

func ApplicationInstanceDataSource() *schema.Resource {
	return &schema.Resource{
		ReadContext: ReadApplicationInstance,
		Schema:      zschema.ApplicationInstance(),
	}
}

func appInstancePoller(c *api_client.ZedcloudAPI) *jobPoller {
	s := c.Settings
	if s == nil {
		s = api_client.DefaultSettings()
	}
	return &jobPoller{
		client:      c.Jobs,
		objectType:  jobs.ObjectTypeEdgeAppInstance,
		intervalMin: s.JobPollIntervalMin,
		intervalMax: s.JobPollIntervalMax,
	}
}

func asyncWrites(c *api_client.ZedcloudAPI) bool {
	return c.Settings == nil || c.Settings.AsyncWrites
}

// appInstanceAPIErrorDiags turns an API error into diagnostics.
func appInstanceAPIErrorDiags(op string, err error) diag.Diagnostics {
	log.Printf("[TRACE] edge application instance %s error: %s", op, spew.Sdump(err))
	if ds, ok := ZsrvResponderToDiags(err); ok {
		return ds
	}
	return diag.Errorf("edge application instance %s error: %s", op, err)
}

// zsrvResponseDiags returns the errors carried in a 200 ZsrvResponse.
func zsrvResponseDiags(resp *models.ZsrvResponse) diag.Diagnostics {
	var diags diag.Diagnostics
	if resp == nil {
		return diags
	}
	for _, e := range resp.Error {
		// FIXME: zedcloud api returns a response that contains and error even in case of success.
		// remove this code once it is fixed on API side.
		if e == nil || (e.ErrorCode != nil && *e.ErrorCode == models.ErrorCodeSuccess) {
			continue
		}
		diags = append(diags, diag.FromErr(errors.New(e.Details))...)
	}
	return diags
}

// isHTTPResponseError reports whether err came from an HTTP response, as
// opposed to a transport failure (timeout, connection reset) after which the
// controller may still have done the work.
func isHTTPResponseError(err error) bool {
	if _, ok := err.(ZsrvResponder); ok {
		return true
	}
	type statusCoder interface{ Code() int }
	var sc statusCoder
	return errors.As(err, &sc)
}

// newAppInstanceID returns a random RFC 4122 version 4 UUID, the form the
// controller generates itself (uuid.New in seine).
func newAppInstanceID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func CreateApplicationInstance(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	_, isDevIDSet := d.GetOk("device_id")
	_, isEdgeNodeClusterSet := d.GetOk("edge_node_cluster")
	if !isDevIDSet && !isEdgeNodeClusterSet {
		return diag.Errorf("either device_id or edge_node_cluster has to be specified")
	}

	if err := checkAppInstanceSnapshotSettings(d, true); err != nil {
		return diag.FromErr(err)
	}

	client := m.(*api_client.ZedcloudAPI)
	name := d.Get("name").(string)

	// The provider picks the id, so it knows the instance's id even if the
	// call times out after the controller accepted it. Then the instance is
	// tracked (tainted) in state instead of orphaned (ENG-3016, UE-177 §4.6).
	// seine keeps a caller-supplied UUID (appInstCreateCommon).
	id, err := newAppInstanceID()
	if err != nil {
		return diag.Errorf("generating an id for edge application instance %q: %s", name, err)
	}
	model := zschema.ApplicationInstanceModel(d)
	model.ID = id

	if asyncWrites(client) {
		// v1 derives the project from the device; v2 rejects a create
		// without projectId up front (seine appInstCreateV2).
		if err := resolveAppInstanceProjectID(ctx, client, model); err != nil {
			return diag.Errorf("edge application instance %q create: %s", name, err)
		}
		jobID, err := client.ApplicationInstanceV2.Create(ctx, model)
		if err != nil {
			if !isHTTPResponseError(err) {
				// The request may have reached the controller.
				d.SetId(id)
			}
			if errors.Is(ctx.Err(), context.Canceled) {
				return keepInterruptedAppInstance(d, m, name, errors.New(
					"terraform was interrupted while the create request was in flight; ZEDCloud may have accepted it"))
			}
			return appInstanceAPIErrorDiags("create", err)
		}
		d.SetId(id)

		if _, err := appInstancePoller(client).wait(ctx, jobID, d.Timeout(schema.TimeoutCreate)); err != nil {
			var failed *jobFailedError
			if errors.As(err, &failed) && !applicationInstanceExists(ctx, client, id) {
				// Nothing was created; do not leave a tainted resource behind.
				d.SetId("")
			}
			var interrupted *jobInterruptedError
			if errors.As(err, &interrupted) {
				return keepInterruptedAppInstance(d, m, name, interrupted)
			}
			var timedOut *jobTimeoutError
			if errors.As(err, &timedOut) {
				return diag.Errorf("edge application instance %q create: %s. The instance is recorded in state "+
					"as tainted, so the next apply replaces it; raise timeouts.create to avoid that", name, err)
			}
			return diag.Errorf("edge application instance %q create: %s", name, err)
		}
	} else {
		params := config.CreateParams().WithContext(ctx)
		params.SetBody(model)

		resp, err := client.ApplicationInstance.Create(params, nil)
		if err != nil {
			if !isHTTPResponseError(err) {
				d.SetId(id)
			}
			return appInstanceAPIErrorDiags("create", err)
		}
		if diags := zsrvResponseDiags(resp.GetPayload()); diags.HasError() {
			return diags
		}
		if objID := resp.GetPayload().ObjectID; objID != "" {
			id = objID
		}
		d.SetId(id)
	}

	// The zedcloud API does not return the object, so read it back.
	diags := readApplicationInstanceAfterWrite(ctx, d, m)
	if diags.HasError() && errors.Is(ctx.Err(), context.Canceled) {
		// Ctrl-C arrived after the job finished, before this read. The
		// instance exists; an error here would taint it (ENG-3127).
		return keepInterruptedAppInstance(d, m, name, errors.New(
			"terraform was interrupted while the created instance was being read back"))
	}
	return diags
}

// projectLookups caches, per provider process, the project of each edge node
// or cluster that resolveAppInstanceProjectID looked up. At high
// parallelism many instances share a few devices (CI-1004: 120 instances on
// two), and a read per instance is load the controller does not need.
var projectLookups = &projectCache{entries: map[string]*projectEntry{}}

type projectCache struct {
	mu      sync.Mutex
	entries map[string]*projectEntry
}

type projectEntry struct {
	done      chan struct{}
	projectID string
	err       error
}

// get returns the cached project for key, or calls fetch once for all
// concurrent callers. Failures are not cached.
func (c *projectCache) get(ctx context.Context, key string, fetch func() (string, error)) (string, error) {
	c.mu.Lock()
	if e, ok := c.entries[key]; ok {
		c.mu.Unlock()
		select {
		case <-e.done:
			if e.err == nil {
				return e.projectID, nil
			}
			// The lookup that failed has already been forgotten; try again.
			return c.get(ctx, key, fetch)
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	e := &projectEntry{done: make(chan struct{})}
	c.entries[key] = e
	c.mu.Unlock()

	e.projectID, e.err = fetch()
	if e.err != nil || e.projectID == "" {
		if e.err == nil {
			e.err = errors.New("no project")
		}
		c.mu.Lock()
		delete(c.entries, key)
		c.mu.Unlock()
	}
	close(e.done)
	return e.projectID, e.err
}

// resolveAppInstanceProjectID fills model.ProjectID from the edge node, or
// from the edge node cluster, when the configuration does not set
// project_id. The synchronous v1 create does this on the controller; the
// async v2 create requires it in the request.
func resolveAppInstanceProjectID(ctx context.Context, client *api_client.ZedcloudAPI, model *models.AppInstance) error {
	if model.ProjectID != nil && *model.ProjectID != "" {
		return nil
	}
	var (
		projectID string
		err       error
	)
	switch {
	case model.DeviceID != nil && *model.DeviceID != "":
		devID := *model.DeviceID
		projectID, err = projectLookups.get(ctx, "device/"+devID, func() (string, error) {
			params := nodecfg.GetByIDParams().WithContext(ctx)
			params.ID = devID
			resp, err := client.Node.GetByID(params, nil)
			if err != nil {
				return "", fmt.Errorf("reading edge node %s to find its project: %w", devID, err)
			}
			if p := resp.GetPayload(); p != nil && p.ProjectID != nil {
				return *p.ProjectID, nil
			}
			return "", nil
		})
	case model.EdgeNodeCluster != nil && model.EdgeNodeCluster.ID != "":
		clusterID := model.EdgeNodeCluster.ID
		projectID, err = projectLookups.get(ctx, "cluster/"+clusterID, func() (string, error) {
			params := clustercfg.NewGetParams().WithContext(ctx)
			params.ID = clusterID
			resp, err := client.Cluster.GetCluster(params, nil)
			if err != nil {
				return "", fmt.Errorf("reading edge node cluster %s to find its project: %w", clusterID, err)
			}
			if p := resp.GetPayload(); p != nil {
				return p.ProjectID, nil
			}
			return "", nil
		})
	}
	if err != nil && err.Error() != "no project" {
		return err
	}
	if projectID == "" {
		return errors.New("project_id is not set and could not be read from the edge node or cluster")
	}
	model.ProjectID = &projectID
	return nil
}

// fetchApplicationInstance reads the instance by name when name is set, else
// by id.
func fetchApplicationInstance(ctx context.Context, d *schema.ResourceData, m interface{}) (*models.AppInstance, error) {
	client := m.(*api_client.ZedcloudAPI)

	if name, ok := d.GetOk("name"); ok {
		params := config.GetByNameParams().WithContext(ctx)
		params.Name = name.(string)
		resp, err := client.ApplicationInstance.GetByName(params, nil)
		if err != nil {
			return nil, err
		}
		return resp.GetPayload(), nil
	}

	id, ok := d.GetOk("id")
	if !ok || id.(string) == "" {
		return nil, errors.New("missing client parameter: name or id")
	}
	params := config.GetByIDParams().WithContext(ctx)
	params.ID = id.(string)
	resp, err := client.ApplicationInstance.GetByID(params, nil)
	if err != nil {
		return nil, err
	}
	return resp.GetPayload(), nil
}

// ReadApplicationInstance is the data source read: a missing instance is an
// error.
func ReadApplicationInstance(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	appInstance, err := fetchApplicationInstance(ctx, d, m)
	if err != nil {
		return appInstanceAPIErrorDiags("read", err)
	}
	if appInstance == nil || appInstance.ID == "" {
		return diag.Errorf("edge application instance read error: the controller returned no instance")
	}
	zschema.SetApplicationInstanceResourceData(d, appInstance)
	d.SetId(appInstance.ID)
	return nil
}

// resourceReadApplicationInstance is the resource refresh: an instance that no
// longer exists is removed from state, so Terraform plans to create it again
// instead of failing every run until `terraform state rm` (UE-177 §4.2).
func resourceReadApplicationInstance(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	appInstance, err := fetchApplicationInstance(ctx, d, m)
	if err != nil {
		if isStatusNotFound(err) {
			log.Printf("[WARN] edge application instance %q (%s) not found, removing it from state", d.Get("name"), d.Id())
			d.SetId("")
			return nil
		}
		return appInstanceAPIErrorDiags("read", err)
	}
	if appInstance == nil || appInstance.ID == "" {
		log.Printf("[WARN] edge application instance %q (%s): the controller returned no instance, removing it from state", d.Get("name"), d.Id())
		d.SetId("")
		return nil
	}
	setApplicationInstanceState(d, appInstance)
	// snapshot_on_update lives in state only; after an import it is unset.
	_ = d.Set("snapshot_on_update", d.Get("snapshot_on_update"))
	d.SetId(appInstance.ID)
	return nil
}

// readApplicationInstanceAfterWrite reads back the instance Create or Update
// just wrote. Under load the write can become visible a moment later, so
// not-found is retried for a while. It never removes the resource from state
// (UE-177 §4.3).
func readApplicationInstanceAfterWrite(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	wantID := d.Id()
	err := resource.RetryContext(ctx, readAfterWriteTimeout, func() *resource.RetryError {
		appInstance, err := fetchApplicationInstance(ctx, d, m)
		if err != nil {
			if isStatusNotFound(err) {
				return resource.RetryableError(err)
			}
			return resource.NonRetryableError(err)
		}
		if appInstance == nil || appInstance.ID == "" {
			return resource.RetryableError(errors.New("the controller returned no instance yet"))
		}
		if wantID != "" && appInstance.ID != wantID {
			return resource.NonRetryableError(fmt.Errorf(
				"name %q belongs to another edge application instance (id %s, expected %s). "+
					"Import it with `terraform import` or choose another name",
				d.Get("name"), appInstance.ID, wantID))
		}
		setApplicationInstanceState(d, appInstance)
		d.SetId(appInstance.ID)
		return nil
	})
	if err != nil {
		return appInstanceAPIErrorDiags("read after write", err)
	}
	return nil
}

// interruptReadTimeout bounds the read of an instance after Ctrl-C. Terraform
// waits for the provider to stop, so it must be short.
var interruptReadTimeout = 5 * time.Second

// keepInterruptedAppInstance runs when Terraform was interrupted while an
// instance was being created: during the create request or while its job ran.
// Returning an error would taint the instance, and the next apply would
// destroy and re-create it although it is fine (or still being created). So
// the resource is never tainted here. Read it back, on a context that is not
// cancelled, and record what the controller returns. When the instance cannot
// be read in time (under load, with many creates in flight, it can become
// visible a few seconds later), keep its id and what the plan said, with a
// warning. The next refresh then decides: an instance that exists is adopted
// with its real state, one that does not exist is dropped from state and
// planned as a plain create, without a destroy. Nothing downstream can run
// after an interrupt.
func keepInterruptedAppInstance(d *schema.ResourceData, m interface{}, name string, interrupted error) diag.Diagnostics {
	ctx, cancel := context.WithTimeout(context.Background(), interruptReadTimeout)
	defer cancel()

	if diags := readApplicationInstanceAfterWrite(ctx, d, m); diags.HasError() {
		return diag.Diagnostics{{
			Severity: diag.Warning,
			Summary:  fmt.Sprintf("edge application instance %q was recorded in state after the interrupt, but could not be read back yet", name),
			Detail: fmt.Sprintf("%s. The instance is not tainted. Run terraform plan: if it exists on ZEDCloud it is "+
				"kept with its real status, otherwise it is created again.", interrupted),
		}}
	}
	return diag.Diagnostics{{
		Severity: diag.Warning,
		Summary:  fmt.Sprintf("edge application instance %q was recorded in state after the interrupt", name),
		Detail: fmt.Sprintf("%s. The instance exists on ZEDCloud and is not tainted. "+
			"Run terraform plan to refresh its status.", interrupted),
	}}
}

// applicationInstanceExists reports whether an instance with id exists. It
// answers true when it cannot tell, so callers keep tracking the resource.
func applicationInstanceExists(ctx context.Context, client *api_client.ZedcloudAPI, id string) bool {
	params := config.GetByIDParams().WithContext(ctx)
	params.ID = id
	_, err := client.ApplicationInstance.GetByID(params, nil)
	if err == nil {
		return true
	}
	return !isStatusNotFound(err)
}

func UpdateApplicationInstance(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	client := m.(*api_client.ZedcloudAPI)
	id := d.Id()
	if id == "" {
		return diag.Errorf("missing client parameter: id")
	}

	// snapshot_on_update lives in state only: changing just that must not
	// send an update (which would itself take a snapshot).
	if !d.HasChangesExcept("snapshot_on_update") {
		return nil
	}
	if err := checkAppInstanceSnapshotSettings(d, true); err != nil {
		return diag.FromErr(err)
	}

	model := zschema.ApplicationInstanceModel(d)
	model.ID = id
	normalizeMaxSnapshots(d, model)

	// ENG-3114: the controller ignores purge.counter in an update and keeps its
	// own counter, which only PUT .../refresh/purge moves. Send back what the
	// controller holds so the update neither fakes nor resets a purge, and
	// request the purge itself once the update is in.
	purgeRequested := purgeCounterIncreased(d)
	oldPurge, _ := d.GetChange("purge")

	// CI-752 / CI-790: lock on the server's current revision, not the state's.
	// See the comment on currentVolumeInstanceRevision.
	cur := currentApplicationInstance(ctx, client, id)
	if cur != nil && cur.Revision != nil {
		model.Revision = cur.Revision
	}
	if cur != nil {
		model.Purge = cur.Purge
	} else {
		model.Purge = nil
	}

	if snapshotOnUpdate, _ := d.Get("snapshot_on_update").(bool); snapshotOnUpdate {
		if diags := updateApplicationInstanceWithSnapshot(ctx, d, client, model); diags.HasError() {
			return diags
		}
	} else if asyncWrites(client) {
		jobID, err := client.ApplicationInstanceV2.Update(ctx, id, model)
		if err != nil {
			return appInstanceAPIErrorDiags("update", err)
		}
		if _, err := appInstancePoller(client).wait(ctx, jobID, d.Timeout(schema.TimeoutUpdate)); err != nil {
			return diag.Errorf("edge application instance %q update: %s", d.Get("name"), err)
		}
	} else {
		params := config.UpdateParams().WithContext(ctx)
		params.ID = id
		params.SetBody(model)

		resp, err := client.ApplicationInstance.Update(params, nil)
		if err != nil {
			return appInstanceAPIErrorDiags("update", err)
		}
		if diags := zsrvResponseDiags(resp.GetPayload()); diags.HasError() {
			return diags
		}
	}

	if purgeRequested {
		if diags := purgeApplicationInstance(ctx, client, id); diags.HasError() {
			// The update is in but the purge is not. Keep the old counter in
			// state so the next plan still asks for it.
			_ = d.Set("purge", oldPurge)
			return diags
		}
	}

	return readApplicationInstanceAfterWrite(ctx, d, m)
}

// purgeCounterOf returns the counter of a purge block as the SDK hands it
// over (a list of at most one map), or 0.
func purgeCounterOf(v interface{}) int {
	l, _ := v.([]interface{})
	if len(l) == 0 {
		return 0
	}
	m, _ := l[0].(map[string]interface{})
	n, _ := m["counter"].(int)
	return n
}

// purgeCounterIncreased reports whether the configuration raised purge.counter.
// The counter is a trigger: raising it purges once, whatever the step.
func purgeCounterIncreased(d *schema.ResourceData) bool {
	oldV, newV := d.GetChange("purge")
	return purgeCounterOf(newV) > purgeCounterOf(oldV)
}

// purgeApplicationInstance asks the controller to purge the instance
// (PUT /v1/apps/instances/id/{id}/refresh/purge). It is the only call that
// purges; the counter in an update body is ignored (ENG-3114).
func purgeApplicationInstance(ctx context.Context, client *api_client.ZedcloudAPI, id string) diag.Diagnostics {
	params := config.NewEdgeApplicationInstanceConfigurationRefreshPurgeEdgeApplicationInstanceParams().WithContext(ctx)
	params.ID = id

	resp, err := client.ApplicationInstance.EdgeApplicationInstanceConfigurationRefreshPurgeEdgeApplicationInstance(params, nil)
	if err != nil {
		return appInstanceAPIErrorDiags("purge", err)
	}
	return zsrvResponseDiags(resp.GetPayload())
}

// setApplicationInstanceState writes the controller's view of the instance
// into d, except for purge.counter: that counter is the controller's own (each
// purge adds one, whatever the configuration says), so the configured value is
// kept and plans converge once the purge has been requested (ENG-3114). After
// an import there is no configured value and the controller's is used.
func setApplicationInstanceState(d *schema.ResourceData, appInstance *models.AppInstance) {
	prior, _ := d.Get("purge").([]interface{})
	zschema.SetApplicationInstanceResourceData(d, appInstance)
	if len(prior) > 0 {
		_ = d.Set("purge", prior)
	}
}

// currentApplicationInstance fetches the app instance as the server holds it
// now. nil means "could not determine"; see currentVolumeInstanceRevision.
func currentApplicationInstance(ctx context.Context, client *api_client.ZedcloudAPI, id string) *models.AppInstance {
	params := config.GetByIDParams().WithContext(ctx)
	params.ID = id

	resp, err := client.ApplicationInstance.GetByID(params, nil)
	if err != nil {
		log.Printf("[TRACE] application instance read error: %s", spew.Sdump(err))
		return nil
	}
	return resp.GetPayload()
}

// currentApplicationInstanceRevision fetches the app instance's revision as the
// server holds it now. nil means "could not determine".
func currentApplicationInstanceRevision(ctx context.Context, client *api_client.ZedcloudAPI, id string) *models.ObjectRevision {
	if cur := currentApplicationInstance(ctx, client, id); cur != nil {
		return cur.Revision
	}
	return nil
}

func DeleteApplicationInstance(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	client := m.(*api_client.ZedcloudAPI)
	id := d.Id()
	if id == "" {
		return diag.Errorf("missing client parameter: id")
	}

	if asyncWrites(client) {
		jobID, err := client.ApplicationInstanceV2.Delete(ctx, id)
		if err != nil {
			if isStatusNotFound(err) {
				d.SetId("")
				return nil
			}
			return appInstanceAPIErrorDiags("delete", err)
		}
		// A COMPLETED delete job is authoritative; no read-back needed.
		if _, err := appInstancePoller(client).wait(ctx, jobID, d.Timeout(schema.TimeoutDelete)); err != nil {
			return diag.Errorf("edge application instance %q delete: %s", d.Get("name"), err)
		}
		d.SetId("")
		return nil
	}

	params := config.DeleteParams().WithContext(ctx)
	params.ID = id
	if _, err := client.ApplicationInstance.Delete(params, nil); err != nil {
		if isStatusNotFound(err) {
			d.SetId("")
			return nil
		}
		return appInstanceAPIErrorDiags("delete", err)
	}

	d.SetId("")
	return nil
}
