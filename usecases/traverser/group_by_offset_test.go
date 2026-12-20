//                           _       _
// __      _____  __ ___   ___  __ _| |_ ___
// \ \ /\ / / _ \/ _` \ \ / / |/ _` | __/ _ \
//  \ V  V /  __/ (_| |\ V /| | (_| | ||  __/
//   \_/\_/ \___|\__,_| \_/ |_|__,_|_|  \___|
//
//  Copyright © 2016 - 2026 Weaviate B.V. All rights reserved.
//
//  CONTACT: hello@weaviate.io
//

package traverser

import (
	"context"
	"fmt"
	"testing"

	"github.com/go-openapi/strfmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/weaviate/weaviate/entities/additional"
	"github.com/weaviate/weaviate/entities/dto"
	"github.com/weaviate/weaviate/entities/filters"
	"github.com/weaviate/weaviate/entities/models"
	"github.com/weaviate/weaviate/entities/search"
	"github.com/weaviate/weaviate/entities/searchparams"
	"github.com/weaviate/weaviate/entities/storobj"
)

type groupSummary struct {
	value string
	count int
	hits  []int
}

// groupByOffsetObjects returns six objects ranked in this order, two per
// category: doc_id 1 and 2 in a, 3 and 4 in b, 5 and 6 in c.
func groupByOffsetObjects() []search.Result {
	categories := []string{"a", "a", "b", "b", "c", "c"}
	results := make([]search.Result, 0, len(categories))
	for i, category := range categories {
		docID := uint64(i + 1)
		results = append(results, search.Result{
			ID:                   strfmt.UUID(fmt.Sprintf("95000000-0000-4000-8000-%012d", docID)),
			DocID:                &docID,
			Dist:                 float32(i) / 10,
			Schema:               map[string]interface{}{"doc_id": i + 1, "category": category},
			AdditionalProperties: models.AdditionalProperties{},
		})
	}
	return results
}

func groupByOffsetKeywordObjects(results []search.Result) ([]*storobj.Object, []float32) {
	objs := make([]*storobj.Object, len(results))
	scores := make([]float32, len(results))
	for i, res := range results {
		objs[i] = &storobj.Object{
			Object: models.Object{ID: res.ID, Class: "TestClass", Properties: res.Schema},
			DocID:  *res.DocID,
		}
		scores[i] = float32(len(results) - i)
	}
	return objs, scores
}

func groupSummariesFromResponse(t *testing.T, res []interface{}) []groupSummary {
	t.Helper()
	out := make([]groupSummary, 0, len(res))
	for _, row := range res {
		addl := row.(map[string]interface{})["_additional"].(models.AdditionalProperties)
		group, ok := addl["group"].(*additional.Group)
		require.True(t, ok)
		hits := make([]int, len(group.Hits))
		for i, hit := range group.Hits {
			hits[i] = hit["doc_id"].(int)
		}
		out = append(out, groupSummary{
			value: group.GroupedBy.Value,
			count: group.Count,
			hits:  hits,
		})
	}
	return out
}

// Offset and limit page the groups, not the objects inside them. nearVector
// groups in the shard and then slices the groups in db.VectorSearch; bm25 and
// hybrid group in the traverser and must skip whole groups the same way.
func TestGroupByOffsetPagesGroups(t *testing.T) {
	cases := []struct {
		offset int
		want   []groupSummary
	}{
		{offset: 0, want: []groupSummary{
			{value: "a", count: 2, hits: []int{1, 2}},
			{value: "b", count: 2, hits: []int{3, 4}},
			{value: "c", count: 2, hits: []int{5, 6}},
		}},
		{offset: 1, want: []groupSummary{
			{value: "b", count: 2, hits: []int{3, 4}},
			{value: "c", count: 2, hits: []int{5, 6}},
		}},
		{offset: 2, want: []groupSummary{
			{value: "c", count: 2, hits: []int{5, 6}},
		}},
	}

	groupBy := &searchparams.GroupBy{Property: "category", Groups: 3, ObjectsPerGroup: 2}

	t.Run("bm25", func(t *testing.T) {
		all := groupByOffsetObjects()
		for _, tc := range cases {
			t.Run(fmt.Sprintf("offset %d", tc.offset), func(t *testing.T) {
				searcher := &fakeVectorSearcher{}
				// db.Search returns the [offset:offset+limit] page of objects.
				searcher.searchFn = func(params dto.GetParams) ([]search.Result, error) {
					start := min(params.Pagination.Offset, len(all))
					end := min(start+params.Pagination.Limit, len(all))
					return all[start:end], nil
				}
				explorer := newHybridDepthTestExplorer(searcher)
				params := dto.GetParams{
					ClassName:      "TestClass",
					Pagination:     &filters.Pagination{Offset: tc.offset, Limit: 6},
					KeywordRanking: &searchparams.KeywordRanking{Query: "common"},
					GroupBy:        groupBy,
				}

				res, err := explorer.GetClass(context.Background(), params)

				require.NoError(t, err)
				assert.Equal(t, tc.want, groupSummariesFromResponse(t, res))
			})
		}
	})

	t.Run("hybrid", func(t *testing.T) {
		all := groupByOffsetObjects()
		for _, tc := range cases {
			t.Run(fmt.Sprintf("offset %d", tc.offset), func(t *testing.T) {
				searcher := &fakeVectorSearcher{}
				searcher.vectorSearchFn = func(params dto.GetParams) ([]search.Result, error) {
					return page(all, params.Pagination), nil
				}
				searcher.sparseObjectSearchFn = func(params dto.GetParams) ([]*storobj.Object, []float32, error) {
					objs, scores := groupByOffsetKeywordObjects(all)
					n := min(params.Pagination.Limit, len(objs))
					return objs[:n], scores[:n], nil
				}
				explorer := newHybridDepthTestExplorer(searcher)
				params := dto.GetParams{
					ClassName:    "TestClass",
					Pagination:   &filters.Pagination{Offset: tc.offset, Limit: 6},
					HybridSearch: &searchparams.HybridSearch{Query: "common", Alpha: 0.5, Vector: []float32{1, 0, 0}},
					GroupBy:      groupBy,
				}

				res, err := explorer.GetClass(context.Background(), params)

				require.NoError(t, err)
				assert.Equal(t, tc.want, groupSummariesFromResponse(t, res))
			})
		}
	})
}
