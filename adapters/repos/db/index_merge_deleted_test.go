//                           _       _
// __      _____  __ ___   ___  __ _| |_ ___
// \ \ /\ / / _ \/ _` \ \ / / |/ _` | __/ _ \
//  \ V  V /  __/ (_| |\ V /| | (_| | ||  __/
//   \_/\_/ \___|\__,_| \_/ |_|\__,_|\__\___|
//
//  Copyright © 2016 - 2026 Weaviate B.V. All rights reserved.
//
//  CONTACT: hello@weaviate.io
//

package db

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/go-openapi/strfmt"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/weaviate/weaviate/entities/models"
	"github.com/weaviate/weaviate/entities/storobj"
	"github.com/weaviate/weaviate/usecases/objects"
)

const mergeDeletedClass = "MergeDeletedRace"

func newMergeDeletedIndex(t *testing.T) (*Index, *Shard) {
	t.Helper()
	_, index, shard := newRepoWithStoredClass(t, storedClassWithTargetVectors(mergeDeletedClass, "good"))
	return index, shard
}

func putMergeDeletedObject(t *testing.T, ctx context.Context, shard *Shard, id strfmt.UUID) {
	t.Helper()
	obj := storobj.FromObject(&models.Object{
		Class:      mergeDeletedClass,
		ID:         id,
		Properties: map[string]interface{}{"title": "first"},
	}, nil, map[string][]float32{"good": {0.1, 0.2, 0.3, 0.4}}, nil)
	require.NoError(t, shard.PutObject(ctx, obj))
}

func mergeDeletedDoc(id strfmt.UUID) objects.MergeDocument {
	return objects.MergeDocument{
		Class:           mergeDeletedClass,
		ID:              id,
		UpdateTime:      time.Now().UnixMilli(),
		PrimitiveSchema: map[string]interface{}{"title": "updated"},
	}
}

// The objects manager only maps ErrDirtyWriteOfDeletedObject to 404; every
// other merge error is reported as a 500. A merge that lost the race against a
// delete must carry that type.
func TestMergeOfDeletedObjectIsDirtyWrite(t *testing.T) {
	ctx := context.Background()
	index, shard := newMergeDeletedIndex(t)
	id := strfmt.UUID(uuid.NewString())

	putMergeDeletedObject(t, ctx, shard, id)
	require.NoError(t, shard.DeleteObject(ctx, id, time.Now()))

	err := index.mergeObject(ctx, mergeDeletedDoc(id), nil, "", 0)
	require.Error(t, err)
	require.ErrorAs(t, err, &objects.ErrDirtyWriteOfDeletedObject{})
}

// Same contract while a delete runs concurrently with a merge on the single
// shard of a non-replicated collection.
func TestConcurrentMergeAndDeleteIsDirtyWrite(t *testing.T) {
	ctx := context.Background()
	index, shard := newMergeDeletedIndex(t)

	for round := 0; round < 30; round++ {
		id := strfmt.UUID(uuid.NewString())
		putMergeDeletedObject(t, ctx, shard, id)

		start := make(chan struct{})
		var wg sync.WaitGroup
		var deleteErr, mergeErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			deleteErr = shard.DeleteObject(ctx, id, time.Now())
		}()
		go func() {
			defer wg.Done()
			<-start
			mergeErr = index.mergeObject(ctx, mergeDeletedDoc(id), nil, "", 0)
		}()
		close(start)
		wg.Wait()

		require.NoError(t, deleteErr)
		if mergeErr != nil {
			require.ErrorAs(t, mergeErr, &objects.ErrDirtyWriteOfDeletedObject{}, "round %d: %v", round, mergeErr)
		}
	}
}
