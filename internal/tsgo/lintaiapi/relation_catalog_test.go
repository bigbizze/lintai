package lintaiapi_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/internal/tsgo/lintaiapi"
)

func TestRelationOperationsCoversAllBaseRelations(t *testing.T) {
	description, err := typescript.New().Describe()
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, relation := range description.BaseRelations {
		declared = append(declared, strings.TrimPrefix(relation.Predicate.Name, description.Namespace+"."))
	}
	slices.Sort(declared)
	if got := lintaiapi.MappedRelationsForTest(); !slices.Equal(got, declared) {
		t.Fatalf("operation table keys=%v, catalog=%v", got, declared)
	}
}
