package engine

import (
	"cmp"
	"fmt"
	"slices"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

type routedRelation struct {
	store factstore.ReadOnlyFactStore
	rows  int
}

type RoutedFactStore struct {
	readOnly      map[ast.PredicateSym]routedRelation
	readOnlyTotal int
	readOverlay   map[ast.PredicateSym]factstore.ReadOnlyFactStore
	virtualBudget *virtualAttemptBudget
	writable      factstore.FactStore
	// counts holds successful Add calls per non-internal writable predicate.
	// Nil disables counting.
	counts map[ast.PredicateSym]int
}

var _ factstore.FactStore = (*RoutedFactStore)(nil)

func (s *RoutedFactStore) lookupReadOnly(pred ast.PredicateSym) (factstore.ReadOnlyFactStore, bool) {
	if s.readOverlay != nil {
		if store, ok := s.readOverlay[pred]; ok {
			return store, true
		}
	}
	if rel, ok := s.readOnly[pred]; ok {
		return rel.store, true
	}
	return nil, false
}

func (s *RoutedFactStore) GetFacts(query ast.Atom, fn func(ast.Atom) error) error {
	if store, ok := s.lookupReadOnly(query.Predicate); ok {
		return store.GetFacts(query, fn)
	}
	return s.writable.GetFacts(query, fn)
}

func (s *RoutedFactStore) Contains(a ast.Atom) bool {
	if store, ok := s.lookupReadOnly(a.Predicate); ok {
		return store.Contains(a)
	}
	return s.writable.Contains(a)
}

func (s *RoutedFactStore) Add(a ast.Atom) bool {
	if _, ok := s.lookupReadOnly(a.Predicate); ok {
		return false
	}
	return s.addWritable(a)
}

func (s *RoutedFactStore) addWritable(a ast.Atom) bool {
	added := s.writable.Add(a)
	if added && s.counts != nil && !a.Predicate.IsInternalPredicate() {
		s.counts[a.Predicate]++
	}
	return added
}

func (s *RoutedFactStore) Merge(other factstore.ReadOnlyFactStore) {
	if other == nil {
		return
	}
	for _, pred := range other.ListPredicates() {
		if _, ok := s.lookupReadOnly(pred); ok {
			continue
		}
		_ = other.GetFacts(ast.NewQuery(pred), func(atom ast.Atom) error {
			s.addWritable(atom)
			return nil
		})
	}
}

func (s *RoutedFactStore) EstimateFactCount() int {
	total := saturatingAddInt(s.readOnlyTotal, s.writable.EstimateFactCount())
	if s.virtualBudget != nil {
		total = saturatingAddInt(total, s.virtualBudget.MemoPairs())
	}
	return total
}

func (s *RoutedFactStore) ListPredicates() []ast.PredicateSym {
	writablePreds := s.writable.ListPredicates()
	seen := make(map[ast.PredicateSym]struct{}, len(s.readOnly)+len(s.readOverlay)+len(writablePreds))
	preds := make([]ast.PredicateSym, 0, len(s.readOnly)+len(s.readOverlay)+len(writablePreds))
	add := func(pred ast.PredicateSym) {
		if _, dup := seen[pred]; dup {
			return
		}
		seen[pred] = struct{}{}
		preds = append(preds, pred)
	}
	for pred := range s.readOnly {
		add(pred)
	}
	for pred := range s.readOverlay {
		add(pred)
	}
	for _, pred := range writablePreds {
		add(pred)
	}
	slices.SortFunc(preds, comparePredicateSym)
	return preds
}

func (s *RoutedFactStore) hasVirtualNonEmpty(pred ast.PredicateSym) (nonEmpty bool, isVirtual bool) {
	store, ok := s.lookupReadOnly(pred)
	if !ok {
		return false, false
	}
	if view, ok := store.(*virtualGraphView); ok {
		return view.graph.hasAnyEdge(), true
	}
	return false, false
}

func comparePredicateSym(a, b ast.PredicateSym) int {
	if c := cmp.Compare(a.Symbol, b.Symbol); c != 0 {
		return c
	}
	return cmp.Compare(a.Arity, b.Arity)
}

type routedReadSet struct {
	readOnly      map[ast.PredicateSym]routedRelation
	readOnlyTotal int
}

func newRoutedReadSet(store factstore.ReadOnlyFactStore, preds map[ast.PredicateSym]struct{}, knownCounts map[ast.PredicateSym]int) (routedReadSet, error) {
	reads := routedReadSet{
		readOnly: make(map[ast.PredicateSym]routedRelation, len(preds)),
	}
	for pred := range preds {
		if _, err := reads.addOne(pred, store, knownCounts); err != nil {
			return routedReadSet{}, err
		}
	}
	return reads, nil
}

func (r *routedReadSet) claimSlot(pred ast.PredicateSym) error {
	if r.readOnly == nil {
		r.readOnly = make(map[ast.PredicateSym]routedRelation)
	}
	if _, exists := r.readOnly[pred]; exists {
		return fmt.Errorf("read-only predicate %s is already owned by another store", pred)
	}
	return nil
}

func (r *routedReadSet) addOne(pred ast.PredicateSym, store factstore.ReadOnlyFactStore, knownCounts map[ast.PredicateSym]int) (int, error) {
	if store == nil {
		return 0, fmt.Errorf("read-only predicate %s requires a non-nil store", pred)
	}
	if err := r.claimSlot(pred); err != nil {
		return 0, err
	}
	n := 0
	if count, known := knownCounts[pred]; known {
		n = count
	} else {
		_ = store.GetFacts(ast.NewQuery(pred), func(ast.Atom) error {
			n++
			return nil
		})
	}
	r.readOnly[pred] = routedRelation{store: store, rows: n}
	r.readOnlyTotal = saturatingAddInt(r.readOnlyTotal, n)
	return n, nil
}

func (r *routedReadSet) reserveVirtual(pred ast.PredicateSym) error {
	if err := r.claimSlot(pred); err != nil {
		return err
	}
	r.readOnly[pred] = routedRelation{}
	return nil
}

func (r routedReadSet) store(writable factstore.FactStore) *RoutedFactStore {
	store, err := r.storeWithReadOverlay(writable, nil, nil)
	if err != nil {
		panic("engine: " + err.Error())
	}
	return store
}

func (r routedReadSet) storeWithReadOverlay(writable factstore.FactStore, overlay map[ast.PredicateSym]factstore.ReadOnlyFactStore, budget *virtualAttemptBudget) (*RoutedFactStore, error) {
	if writable == nil {
		panic("engine: RoutedFactStore requires a non-nil writable store")
	}
	store := &RoutedFactStore{
		readOnly:      r.readOnly,
		readOnlyTotal: r.readOnlyTotal,
		virtualBudget: budget,
		writable:      writable,
	}
	if len(overlay) > 0 {
		store.readOverlay = make(map[ast.PredicateSym]factstore.ReadOnlyFactStore, len(overlay))
		for pred, src := range overlay {
			if src == nil {
				return nil, fmt.Errorf("read overlay predicate %s requires a non-nil store", pred)
			}
			if rel, exists := r.readOnly[pred]; exists && rel.store != nil {
				return nil, fmt.Errorf("read overlay cannot shadow materialized read-only predicate %s", pred)
			}
			store.readOverlay[pred] = src
		}
	}
	var missing ast.PredicateSym
	hasMissing := false
	for pred, rel := range r.readOnly {
		if rel.store != nil {
			continue
		}
		if _, bound := store.readOverlay[pred]; !bound {
			if !hasMissing || comparePredicateSym(pred, missing) < 0 {
				missing = pred
				hasMissing = true
			}
		}
	}
	if hasMissing {
		return nil, fmt.Errorf("virtual predicate %s has no bound view", missing)
	}
	return store, nil
}
