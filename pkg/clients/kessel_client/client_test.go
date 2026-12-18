package kessel_client

import (
	"testing"

	"github.com/project-kessel/kessel-sdk-go/kessel/inventory/v1beta2"
	"github.com/stretchr/testify/assert"
	"google.golang.org/genproto/googleapis/rpc/status"
)

func bulkPair(relation string, allowed v1beta2.Allowed) *v1beta2.CheckBulkResponsePair {
	return &v1beta2.CheckBulkResponsePair{
		Request:  &v1beta2.CheckBulkRequestItem{Relation: relation},
		Response: &v1beta2.CheckBulkResponsePair_Item{Item: &v1beta2.CheckBulkResponseItem{Allowed: allowed}},
	}
}

func TestBulkResults(t *testing.T) {
	resp := &v1beta2.CheckBulkResponse{Pairs: []*v1beta2.CheckBulkResponsePair{
		bulkPair("allowed", v1beta2.Allowed_ALLOWED_TRUE),
		bulkPair("denied", v1beta2.Allowed_ALLOWED_FALSE),
		{
			Request:  &v1beta2.CheckBulkRequestItem{Relation: "errored"},
			Response: &v1beta2.CheckBulkResponsePair_Error{Error: &status.Status{Message: "unknown relation"}},
		},
		bulkPair("not-requested", v1beta2.Allowed_ALLOWED_TRUE),
	}}

	got := bulkResults([]string{"allowed", "denied", "errored", "missing"}, resp)

	assert.Equal(t, map[string]bool{
		"allowed": true,
		"denied":  false,
		"errored": false,
		"missing": false,
	}, got)
}
