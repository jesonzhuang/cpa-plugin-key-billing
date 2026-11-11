package billing

import "time"

// MaxContextLimit bounds a per-key context window cap. It is high enough for
// the largest model windows today and only guards against typos.
const MaxContextLimit int64 = 10_000_000

// ContextBlock reports why a key's requests are being refused.
type ContextBlock struct {
	Blocked bool
	Limit   int64
	// Used is the input token count reported by the request that exceeded Limit.
	Used int64
	At   time.Time
}

// SetContextLimit configures the largest input context one request may use.
// Zero removes the limit. Any change also clears an existing block: the operator
// has just made a deliberate decision about this key.
func (s *Store) SetContextLimit(scope string, limit int64) error {
	scope = normalizeScope(scope)
	if scope == "" {
		return invalidf("API key identifier is required")
	}
	if limit < 0 || limit > MaxContextLimit {
		return invalidf("Context limit must be an integer from 0 to %d", MaxContextLimit)
	}

	_, err := editConfiguration(s, func(state *State) (struct{}, Changes, error) {
		key := state.liveKey(scope)
		if key == nil {
			return struct{}{}, Changes{}, notFoundf("API key %q does not exist", scope)
		}
		if key.ContextLimit == limit && key.ContextBlockedAt.IsZero() && key.ContextBlockedTokens == 0 {
			return struct{}{}, Changes{}, nil
		}
		key.ContextLimit = limit
		key.ContextBlockedAt = time.Time{}
		key.ContextBlockedTokens = 0
		return struct{}{}, Changes{Keys: []string{scope}}, nil
	})
	return err
}

// ResetContextBlock lifts a context-limit block without changing the limit.
func (s *Store) ResetContextBlock(scope string) error {
	scope = normalizeScope(scope)
	if scope == "" {
		return invalidf("API key identifier is required")
	}

	_, err := editConfiguration(s, func(state *State) (struct{}, Changes, error) {
		key := state.liveKey(scope)
		if key == nil {
			return struct{}{}, Changes{}, notFoundf("API key %q does not exist", scope)
		}
		if key.ContextBlockedAt.IsZero() && key.ContextBlockedTokens == 0 {
			return struct{}{}, Changes{}, nil
		}
		key.ContextBlockedAt = time.Time{}
		key.ContextBlockedTokens = 0
		return struct{}{}, Changes{Keys: []string{scope}}, nil
	})
	return err
}

// ContextBlockState reports whether new requests for scope must be refused.
func (s *Store) ContextBlockState(scope string) ContextBlock {
	scope = normalizeScope(scope)
	if scope == "" {
		return ContextBlock{}
	}
	var result ContextBlock
	s.read(func(state *State) {
		key := state.liveKey(scope)
		if key == nil || key.ContextLimit <= 0 || key.ContextBlockedAt.IsZero() {
			return
		}
		result = ContextBlock{Blocked: true, Limit: key.ContextLimit, Used: key.ContextBlockedTokens, At: key.ContextBlockedAt}
	})
	return result
}

// EnforceContextLimit blocks a live key whose reported request exceeded its
// context limit. The reported request has already run, so the block applies to
// following requests only. It returns the block and whether this call set it.
func (s *Store) EnforceContextLimit(scope string, inputTokens int64) (ContextBlock, bool) {
	scope = normalizeScope(scope)
	if scope == "" || inputTokens <= 0 {
		return ContextBlock{}, false
	}

	block := ContextBlock{Blocked: true, Used: inputTokens}
	newlyBlocked := false
	now := s.Now()
	updateResult(s, func(state *State) (struct{}, Changes) {
		key := state.liveKey(scope)
		if key == nil || key.ContextLimit <= 0 || inputTokens <= key.ContextLimit {
			block.Blocked = false
			return struct{}{}, Changes{}
		}
		block.Limit = key.ContextLimit
		block.At = now
		if !key.ContextBlockedAt.IsZero() {
			// Keep the first violation; retries and later requests must not move it.
			block.Used = key.ContextBlockedTokens
			block.At = key.ContextBlockedAt
			return struct{}{}, Changes{}
		}
		key.ContextBlockedAt = now
		key.ContextBlockedTokens = inputTokens
		newlyBlocked = true
		return struct{}{}, Changes{Keys: []string{scope}}
	})
	if !newlyBlocked {
		return block, false
	}
	return block, true
}
