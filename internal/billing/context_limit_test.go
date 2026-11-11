package billing

import (
	"testing"
	"time"
)

func contextLimitStore(t *testing.T) *Store {
	t.Helper()
	store := NewStore(func(string) (Repository, error) {
		return &memoryRepository{state: NewState()}, nil
	}, nil)
	t.Cleanup(store.Close)
	if err := store.Configure(testConfig(t)); err != nil {
		t.Fatalf("Configure error = %v", err)
	}
	store.ReplaceAll(func(state *State) {
		state.Keys["scope-a"] = &KeyState{Preview: "sk-…a", InConfig: true}
		state.Keys["scope-b"] = &KeyState{Preview: "sk-…b", InConfig: true}
	})
	return store
}

func TestSetContextLimitValidatesAndClearsBlocks(t *testing.T) {
	store := contextLimitStore(t)

	if err := store.SetContextLimit("scope-a", -1); err == nil {
		t.Fatal("accepted a negative context limit")
	}
	if err := store.SetContextLimit("scope-a", MaxContextLimit+1); err == nil {
		t.Fatal("accepted an oversized context limit")
	}
	if err := store.SetContextLimit("", 10); err == nil {
		t.Fatal("accepted a blank scope")
	}
	if err := store.SetContextLimit("missing", 10); err == nil {
		t.Fatal("accepted an unknown key")
	}
	if err := store.SetContextLimit("scope-a", 1000); err != nil {
		t.Fatalf("SetContextLimit error = %v", err)
	}
	for _, view := range store.KeyViews() {
		if view.Scope == "scope-a" && view.ContextLimit != 1000 {
			t.Fatalf("context limit = %d, want 1000", view.ContextLimit)
		}
	}

	if _, blocked := store.EnforceContextLimit("scope-a", 2000); !blocked {
		t.Fatal("over-limit usage did not block the key")
	}
	if err := store.SetContextLimit("scope-a", 5000); err != nil {
		t.Fatalf("SetContextLimit error = %v", err)
	}
	if state := store.ContextBlockState("scope-a"); state.Blocked {
		t.Fatalf("changing the limit left the key blocked: %+v", state)
	}
	if err := store.SetContextLimit("scope-a", 0); err != nil {
		t.Fatalf("SetContextLimit (unlimited) error = %v", err)
	}
}

func TestEnforceContextLimitBlocksOnlyOverLimitLiveKeys(t *testing.T) {
	store := contextLimitStore(t)

	if block, blocked := store.EnforceContextLimit("scope-b", 1_000_000); blocked || block.Blocked {
		t.Fatalf("unlimited key was blocked: %+v", block)
	}
	if block, blocked := store.EnforceContextLimit("scope-a", 1_000_000); blocked || block.Blocked {
		t.Fatalf("key without a limit was blocked: %+v", block)
	}

	if err := store.SetContextLimit("scope-a", 1000); err != nil {
		t.Fatalf("SetContextLimit error = %v", err)
	}
	// Exactly at the limit is still allowed.
	if block, blocked := store.EnforceContextLimit("scope-a", 1000); blocked || block.Blocked {
		t.Fatalf("request at the limit was blocked: %+v", block)
	}

	block, blocked := store.EnforceContextLimit("scope-a", 1500)
	if !blocked || !block.Blocked || block.Limit != 1000 || block.Used != 1500 {
		t.Fatalf("over-limit report = %+v, blocked=%v", block, blocked)
	}
	// A later, larger report must not move the first violation.
	if _, again := store.EnforceContextLimit("scope-a", 3000); again {
		t.Fatal("a second over-limit report re-blocked the key")
	}
	if state := store.ContextBlockState("scope-a"); !state.Blocked || state.Used != 1500 {
		t.Fatalf("block state = %+v, want the first violation", state)
	}

	if err := store.ResetContextBlock("scope-a"); err != nil {
		t.Fatalf("ResetContextBlock error = %v", err)
	}
	if state := store.ContextBlockState("scope-a"); state.Blocked {
		t.Fatalf("reset left the key blocked: %+v", state)
	}
	if err := store.ResetContextBlock("missing"); err == nil {
		t.Fatal("accepted an unknown key")
	}
}

func TestDeletedKeysAreNeverBlocked(t *testing.T) {
	store := contextLimitStore(t)
	if err := store.SetContextLimit("scope-a", 1000); err != nil {
		t.Fatalf("SetContextLimit error = %v", err)
	}
	store.ReplaceAll(func(state *State) {
		state.Keys["scope-a"].DeletedAt = time.Unix(100, 0)
	})
	if block, blocked := store.EnforceContextLimit("scope-a", 5000); blocked || block.Blocked {
		t.Fatalf("deleted key was blocked: %+v", block)
	}
	if state := store.ContextBlockState("scope-a"); state.Blocked {
		t.Fatalf("deleted key reports a block: %+v", state)
	}
}
