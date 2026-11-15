package session

import (
	"context"
	"sync"
	"testing"

	"jad/backend-go/internal/tools"
)

func TestAnsweringModelIsNilSafeAndEmptyMeansPrimary(t *testing.T) {
	var none *AnsweringModel
	none.Record(&tools.ModelInfo{Alias: "x"})
	if none.Fallback() != nil {
		t.Fatalf("nil holder reported a fallback")
	}
	if AnsweringModelFrom(context.Background()) != nil {
		t.Fatalf("a context without a holder returned one")
	}
	if (&AnsweringModel{}).Fallback() != nil {
		t.Fatalf("an empty holder reported a fallback")
	}
}

func TestAnsweringModelLastWriteWinsAndPrimaryClears(t *testing.T) {
	holder := &AnsweringModel{}
	ctx := WithAnsweringModel(context.Background(), holder)
	if AnsweringModelFrom(ctx) != holder {
		t.Fatalf("the context did not return its holder")
	}
	holder.Record(&tools.ModelInfo{Alias: "first", File: "/m/first.json"})
	holder.Record(&tools.ModelInfo{Alias: "second", File: "/m/second.json", BaseFile: "/m/base.json", Effort: "high"})
	got := holder.Fallback()
	if got == nil || got.Alias != "second" || got.File != "/m/second.json" || got.BaseFile != "/m/base.json" || got.Effort != "high" {
		t.Fatalf("last write did not win: %+v", got)
	}
	holder.Record(nil)
	if holder.Fallback() != nil {
		t.Fatalf("the primary answering did not clear the fallback")
	}
}

func TestAnsweringModelKeepsItsOwnCopy(t *testing.T) {
	holder := &AnsweringModel{}
	target := &tools.ModelInfo{Alias: "fb"}
	holder.Record(target)
	target.Alias = "changed"
	got := holder.Fallback()
	if got.Alias != "fb" {
		t.Fatalf("holder shares the caller's value: %+v", got)
	}
	got.Alias = "changed"
	if holder.Fallback().Alias != "fb" {
		t.Fatalf("holder returned its own value")
	}
}

func TestAnsweringModelHoldersAreIsolatedPerContext(t *testing.T) {
	first, second := &AnsweringModel{}, &AnsweringModel{}
	firstCtx := WithAnsweringModel(context.Background(), first)
	secondCtx := WithAnsweringModel(context.Background(), second)
	AnsweringModelFrom(firstCtx).Record(&tools.ModelInfo{Alias: "a"})
	if AnsweringModelFrom(secondCtx).Fallback() != nil {
		t.Fatalf("a write leaked into another context's holder")
	}
}

func TestAnsweringModelConcurrentUse(t *testing.T) {
	holder := &AnsweringModel{}
	var group sync.WaitGroup
	for index := 0; index < 8; index++ {
		group.Add(2)
		go func() { defer group.Done(); holder.Record(&tools.ModelInfo{Alias: "fb"}) }()
		go func() { defer group.Done(); _ = holder.Fallback() }()
	}
	group.Wait()
}
