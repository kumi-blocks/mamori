//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-events/go/cloudevent"
	"github.com/kumi-blocks/libs/kumi-license/go/license"
	"github.com/kumi-blocks/libs/kumi-license/go/license/licensetest"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
	"github.com/kumi-blocks/libs/kumi-testkit/go"
	"github.com/kumi-blocks/libs/kumi-testkit/go/kafkatest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/tenanttest"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/kumi-blocks/mamori/internal/platform/bootstrap"
)

const (
	decisionTopic = "mamori.decision.v1"
	reviewTopic   = "mamori.review.v1"
	policyTopic   = "mamori.policy.v1"
	auditTopic    = "mamori.audit.v1"
)

func TestTheRelayDeliversEachEventOnceWithoutWhatTheCallerSent(t *testing.T) {
	broker, err := startBroker()
	if err != nil {
		t.Fatal(err)
	}
	api := newTenantInstance(t)
	verifier := setWorkerEnv(t, broker, api.tenant)
	policyID := api.bind(`"rules":[{"code":"risk","expression":"metadata.risk == \"high\"","effect":"deny"}],"limits":[]`, "enforce")
	decide := func(key, metadata, outcome string) string {
		t.Helper()
		got := api.require(api.decide(key, `{"context":"pix","operation":"transfer","asset":"BRL","amount":"10",
"source":{"account":"secret-source","group":"secret-group"},"destination":{"account":"secret-destination"},
"initiator":{"id":"secret-initiator"},"metadata":{"note":"secret-note"`+metadata+`}}`), http.StatusCreated)
		api.requireField(got, "outcome", outcome)
		return got.id()
	}
	denied := decide("denied", `,"risk":"high"`, "deny")
	approved, refused, forgotten := decide("approved", "", "review"), decide("refused", "", "review"), decide("forgotten", "", "review")
	api.require(api.asPerson(http.MethodPost, "/reviews/"+approved+"/approve", `{"attempt":1,"reason":"known customer"}`), http.StatusOK)
	api.require(api.asPerson(http.MethodPost, "/reviews/"+refused+"/refuse", `{"attempt":1,"reason":"known customer"}`), http.StatusOK)
	decide("allowed", `,"risk":"low"`, "allow")
	relayOutbox(t, api.tenant, verifier)
	api.clock.Advance(24 * time.Hour)
	if out, expireErr := newJobs(t, api.clock).ExpireLapsed(tenanttest.NewContext(api.tenant), 10); expireErr != nil || out.Expired == 0 {
		t.Fatalf("expire = %+v, %v", out, expireErr)
	}
	deniedLater := decide("denied-later", `,"risk":"high"`, "deny")
	relayOutbox(t, api.tenant, verifier)

	for _, topic := range []struct {
		name, subject string
		fields        []string
		want          []string
	}{
		{name: decisionTopic, subject: "decision_id", fields: []string{"decision_id", "outcome", "policy_id"}, want: []string{
			"mamori.decision.denied.v1 by app gateway: " + denied + " deny " + policyID,
			"mamori.decision.denied.v1 by app gateway: " + deniedLater + " deny " + policyID,
			"mamori.decision.review_opened.v1 by app gateway: " + approved + " review " + policyID,
			"mamori.decision.review_opened.v1 by app gateway: " + refused + " review " + policyID,
			"mamori.decision.review_opened.v1 by app gateway: " + forgotten + " review " + policyID,
		}},
		{name: reviewTopic, subject: "decision_id", fields: []string{"decision_id", "attempt", "amount"}, want: []string{
			"mamori.review.approved.v1 by user ana: " + approved + " 1 10",
			"mamori.review.refused.v1 by user ana: " + refused + " 1 10",
			"mamori.review.expired.v1 by system mamori: " + forgotten + " 1 10",
		}},
		{name: policyTopic, subject: "policy_id", fields: []string{"policy_id", "version"}, want: []string{
			"mamori.policy.published.v1 by user ana: " + policyID + " 1",
		}},
		{name: auditTopic, subject: "id", fields: []string{"action", "target_id"}, want: []string{
			"mamori.audit.recorded.v1 by user ana: policy.publish " + policyID,
			"mamori.audit.recorded.v1 by user ana: context.change pix",
			"mamori.audit.recorded.v1 by user ana: review.approved " + approved,
			"mamori.audit.recorded.v1 by user ana: review.refused " + refused,
			"mamori.audit.recorded.v1 by app gateway: decision.deny " + denied,
			"mamori.audit.recorded.v1 by app gateway: decision.deny " + deniedLater,
		}},
	} {
		events := readEvents(t, broker, topic.name, api.tenant)
		got := make([]string, 0, len(events))
		for _, event := range events {
			var payload map[string]any
			if err = json.Unmarshal(event.Data, &payload); err != nil {
				t.Fatalf("%s has a payload that does not decode: %v", event.Type, err)
			}
			if payload[topic.subject] != event.Subject {
				t.Errorf("%s has the subject %s and the %s %v", event.Type, event.Subject, topic.subject, payload[topic.subject])
			}
			line := event.Type + " by " + event.Actor.Type + " " + event.Actor.ID + ":"
			for _, field := range topic.fields {
				line += fmt.Sprint(" ", payload[field])
			}
			got = append(got, line)
		}
		slices.Sort(got)
		slices.Sort(topic.want)
		if !slices.Equal(got, topic.want) {
			t.Errorf("%s has\n%s\nwant\n%s", topic.name, strings.Join(got, "\n"), strings.Join(topic.want, "\n"))
		}
	}
}

// setWorkerEnv configures a process that runs only the relay, on the jobs role and for tenant alone: the outboxes of
// the other tests stay out of the topics.
func setWorkerEnv(t *testing.T, broker *kafkatest.Broker, tenant tenancy.Tenant) *license.Verifier {
	t.Helper()
	registry := tenanttest.NewFixture("mamori", 0)
	registry.AddTenant(tenant)
	tenantsFile, licenseFile := filepath.Join(t.TempDir(), "tenants.json"), filepath.Join(t.TempDir(), "license.jwt")
	if err := registry.WriteFile(tenantsFile); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(tenantsFile)
	if err != nil {
		t.Fatal(err)
	}
	issuer := licensetest.NewIssuer(t)
	contract := licensetest.BuildLicense([]string{"mamori"}, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	contract.RegistrySHA256 = license.HashRegistry(raw)
	if err = os.WriteFile(licenseFile, issuer.Issue(t, contract), 0o600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"RUN_MODE":                 "worker",
		"MAMORI_WORKERS":           "relay",
		"MAMORI_JOBS_DATABASE_URL": jobsURL,
		"DATABASE_SCHEMA":          baseSchema,
		"KAFKA_BROKERS":            strings.Join(broker.Seeds, ","),
		"TENANCY_FEED":             "file",
		"TENANCY_FEED_FILE":        tenantsFile,
		"LICENSE_FILE":             licenseFile,
		"ADMIN_ADDR":               "127.0.0.1:0",
		"OTEL_SDK_DISABLED":        "true",
		"SHUTDOWN_DRAIN_DELAY":     "0s",
	} {
		t.Setenv(key, value)
	}
	return issuer.BuildVerifier(t)
}

// relayOutbox runs the worker process until the outbox of tenant has nothing left to send.
func relayOutbox(t *testing.T, tenant tenancy.Tenant, verifier *license.Verifier) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- bootstrap.Run(ctx, "test", bootstrap.WithLicenseVerifier(verifier)) }()
	defer func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Errorf("the worker stopped with an error: %v", err)
		}
	}()
	conn := connect(t, appURL, tenant.ID)
	testkit.WaitFor(t, "the relay to send the outbox", func() bool {
		return queryInt(t, conn, `SELECT count(*) FROM outbox WHERE published_at IS NULL`) == 0
	})
}

// readEvents is every event of tenant on topic up to its end, so a repeated one shows. No worker may be running.
func readEvents(t *testing.T, broker *kafkatest.Broker, topic string, tenant tenancy.Tenant) []cloudevent.Event {
	t.Helper()
	client, err := kgo.NewClient(kgo.SeedBrokers(broker.Seeds...))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ends, err := kadm.NewClient(client).ListEndOffsets(context.Background(), topic)
	if err == nil {
		err = ends.Error()
	}
	if err != nil {
		t.Fatal(err)
	}
	var count int64
	ends.Each(func(end kadm.ListedOffset) { count += end.Offset })
	var events []cloudevent.Event
	for _, record := range broker.ReadRecords(t, topic, int(count)) {
		headers := kafkatest.ReadHeaders(record)
		if headers[cloudevent.HeaderTenantID] != tenant.ID.String() {
			continue
		}
		if sent := fmt.Sprint(headers, string(record.Value)); strings.Contains(sent, "secret") {
			t.Errorf("an event of %s has what the caller sent: %s", topic, sent)
		}
		got, parseErr := cloudevent.ParseRecord(record)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		kafkatest.AssertCloudEvent(t, record, kafkatest.CloudEvent{Type: got.Type, TenantID: tenant.ID.String(), AggregateID: got.Subject})
		want := got
		want.Source, want.DataSchema, want.DataContentType = "/mamori", "urn:kumi:schema:mamori:"+got.Type, "application/json"
		want.AggregateType, want.AggregateVersion = strings.Split(topic, ".")[1], 1
		if !reflect.DeepEqual(got, want) || got.Time.IsZero() {
			t.Errorf("event of %s = %+v, want %+v", topic, got, want)
		}
		events = append(events, got)
	}
	return events
}
