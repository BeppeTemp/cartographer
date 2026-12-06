package mcpserver

import (
	"sync"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// kbSearchState is what the search of one KB needs: the KB, its reconciled
// indexes and the logs a search of that KB writes. RegisterKBTools fills it,
// so that the handler of another KB can run a pass over this one (searchKB)
// without a second server component; the pattern of readRefreshes
// (gitwrap.go).
type kbSearchState struct {
	k      *kb.KB
	rec    *searchReconciler
	deps   Deps
	misses *searchMissLog
	reads  *readAccessLog
}

// searchStates maps *kb.KB to its *kbSearchState. KBs live as long as the
// server, so entries are never removed.
var searchStates sync.Map

func setSearchState(st *kbSearchState) { searchStates.Store(st.k, st) }

// searchStateFor returns the search state of k, nil for a KB the server did
// not register: a KB with no state is never searched by another.
func searchStateFor(k *kb.KB) *kbSearchState {
	v, ok := searchStates.Load(k)
	if !ok {
		return nil
	}
	return v.(*kbSearchState)
}
