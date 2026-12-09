package core

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestAGYHistoricalAliasesAreMaskedAcrossHistoryAndReplay(t *testing.T) {
	service, user, parameters := agyFixture(t)
	const original = "agy-温州润晨-20261210001"
	const displayed = "agy-xxxx-20261210001"
	const remoteID = "9007199254740993"
	parameters["remark"] = "温州润晨 account"
	var calls int
	service.Transport = storageTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["remark"] != parameters["remark"] {
			t.Fatal("display masking modified the upstream request", err)
		}
		return apiRemoteResponse(200, `{"id":9007199254740993,"alias":"agy-温州润晨-20261210001"}`), nil
	})
	input := agyInput(parameters, "agy-mask-history-request-01")
	created, err := service.Create(context.Background(), user.ID, input, "web", nil)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := ParseBusinessID(created.Submission.ID)
	// Simulate old stored results, including nested/raw JSON diagnostics. No data
	// migration or another supplier request should be required to mask these.
	resultJSON := `{"id":9007199254740993,"alias":"agy-温州润晨-20261210001","extra":[{"alias":"agy-\u6e29\u5dde\u6da6\u6668-20261210001"}]}`
	message := "温州润晨 accepted " + original
	errorBody := `{"alias":"agy-\u6E29\u5DDE\u6DA6\u6668-20261210001","message":"温\u5dde润晨"}`
	if err := service.Store.DB.Model(&AGYProtocolExecution{}).Where("submission_id = ?", id).Updates(map[string]any{
		"result_json": resultJSON, "message": message, "error_body": errorBody,
	}).Error; err != nil {
		t.Fatal(err)
	}
	assertDetail := func(detail AGYSubmissionDetail) {
		t.Helper()
		if detail.Submission.RemoteAlias == nil || *detail.Submission.RemoteAlias != displayed || detail.Submission.RemoteID == nil || *detail.Submission.RemoteID != remoteID {
			t.Fatalf("wrong public identity: %+v", detail.Submission)
		}
		raw, err := json.Marshal(detail)
		if err != nil || strings.Contains(string(raw), "温州润晨") || strings.Contains(strings.ToLower(string(raw)), `\u6e29`) {
			t.Fatal("historical response exposed supplier branding", string(raw), err)
		}
		if !strings.Contains(string(raw), `"id":9007199254740993`) || !strings.Contains(string(raw), displayed) {
			t.Fatal("masking changed the return ID or alias suffix", string(raw))
		}
	}
	for _, scope := range []AGYSubmissionScope{{OwnerIDs: []uint64{user.ID}}, {All: true}} {
		detail, err := service.Store.AGYSubmissionDetail(context.Background(), scope, id)
		if err != nil {
			t.Fatal(err)
		}
		assertDetail(detail)
		for _, query := range []string{"", displayed, "xxxx-20261210001", remoteID} {
			page, err := service.Store.ListAGYSubmissions(context.Background(), scope, AGYListInput{Page: 1, Search: query})
			if err != nil || page.Total != 1 || len(page.Items) != 1 || *page.Items[0].RemoteAlias != displayed {
				t.Fatalf("public alias search failed for %q: %+v %v", query, page, err)
			}
		}
	}
	replay, err := service.Create(context.Background(), user.ID, input, "web", nil)
	if err != nil || calls != 1 {
		t.Fatal("masked replay repeated submission", calls, err)
	}
	assertDetail(replay)
	var record AGYSubmission
	var execution AGYProtocolExecution
	if err := service.Store.DB.First(&record, id).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.Store.DB.Where("submission_id = ?", id).First(&execution).Error; err != nil {
		t.Fatal(err)
	}
	if record.RemoteAlias == nil || *record.RemoteAlias != original || execution.ResultJSON != resultJSON || execution.ErrorBody != errorBody || execution.Message == nil || *execution.Message != message {
		t.Fatal("reading history rewrote upstream reconciliation evidence")
	}
}

func TestAGYUnrelatedAndAlreadyMaskedAliasesStayUnchanged(t *testing.T) {
	for _, alias := range []string{"agy-xxxx-20261210001", "agy-another-20261210002"} {
		t.Run(alias, func(t *testing.T) {
			service, user, parameters := agyFixture(t)
			service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
				return apiRemoteResponse(200, `{"id":860077,"alias":"`+alias+`"}`), nil
			})
			result, err := service.Create(context.Background(), user.ID, agyInput(parameters, "agy-mask-unchanged-0001"), "web", nil)
			if err != nil || result.Submission.RemoteAlias == nil || *result.Submission.RemoteAlias != alias || *result.Submission.RemoteID != "860077" {
				t.Fatal("unrelated alias or return ID changed", err)
			}
			page, err := service.Store.ListAGYSubmissions(context.Background(), AGYSubmissionScope{OwnerIDs: []uint64{user.ID}}, AGYListInput{Page: 1, Search: alias})
			if err != nil || page.Total != 1 {
				t.Fatal("unchanged alias cannot be found", err)
			}
		})
	}
}
