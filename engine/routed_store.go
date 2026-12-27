package engine

import (
	"cmp"
	"fmt"
	"slices"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

type routedRelationKind uint8

const (
	routedRelationMissing routedRelationKind = iota
	routedRelationKnownCount
	routedRelationMissingCount
	routedRelationVirtual
)

type routedRelation struct {
	store factstore.ReadOnlyFactStore
	rows  int
	kind  routedRelationKind
}

type RoutedFactStore struct {
	readOnly       map[ast.PredicateSym]routedRelation
	readOnlyTotal  int
	virtualOverlay map[ast.PredicateSym]factstore.ReadOnlyFactStore
	virtualBudget  *virtualAttemptBudget
	writable       factstore.FactStore
	// counts holds successful Add calls per non-internal writable predicate.
	// Nil disables counting.
	counts map[ast.PredicateSym]int
}

var _ factstore.FactStore = (*RoutedFactStore)(nil)

func (s *RoutedFactStore) lookupReadOnly(pred ast.PredicateSym) (factstore.ReadOnlyFactStore, bool) {
	if s.virtualOverlay != nil {
		if store, ok := s.virtualOverlay[pred]; ok {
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
		if store == nil {
			return fmt.Errorf("virtual predicate %s has no bound view", query.Predicate)
		}
		return store.GetFacts(query, fn)
	}
	return s.writable.GetFacts(query, fn)
}

func (s *RoutedFactStore) Contains(a ast.Atom) bool {
	if store, ok := s.lookupReadOnly(a.Predicate); ok {
		if store == nil {
			return false
		}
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
	seen := make(map[ast.PredicateSym]struct{}, len(s.readOnly)+len(s.virtualOverlay)+len(writablePreds))
	preds := make([]ast.PredicateSym, 0, len(s.readOnly)+len(s.virtualOverlay)+len(writablePreds))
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
	for pred := range s.virtualOverlay {
		add(pred)
	}
	for _, pred := range writablePreds {
		add(pred)
	}
	slices.SortFunc(preds, comparePredicateSym)
	return preds
}

func (s *RoutedFactStore) bindVirtual(pred ast.PredicateSym, view factstore.ReadOnlyFactStore) error {
	if view == nil {
		return fmt.Errorf("virtual predicate %s requires a non-nil view", pred)
	}
	if rel, exists := s.readOnly[pred]; exists && rel.kind != routedRelationVirtual {
		return fmt.Errorf("virtual overlay cannot shadow materialized read-only predicate %s", pred)
	}
	if s.virtualOverlay == nil {
		s.virtualOverlay = make(map[ast.PredicateSym]factstore.ReadOnlyFactStore)
	}
	s.virtualOverlay[pred] = view
	return nil
}

func (s *RoutedFactStore) setVirtualBudget(budget *virtualAttemptBudget) {
	s.virtualBudget = budget
}

func (s *RoutedFactStore) cloneWithVirtualOverlay(writable factstore.FactStore, views map[ast.PredicateSym]factstore.ReadOnlyFactStore, budget *virtualAttemptBudget) (*RoutedFactStore, error) {
	reads := routedReadSet{
		readOnly:      s.readOnly,
		readOnlyTotal: s.readOnlyTotal,
	}
	return reads.storeWithVirtualOverlay(writable, views, budget)
}

func (s *RoutedFactStore) hasVirtualNonEmpty(pred ast.PredicateSym) (nonEmpty bool, isVirtual bool) {
	store, ok := s.lookupReadOnly(pred)
	if !ok || store == nil {
		return false, false
	}
	if edgeChecker, ok := store.(interface{ hasAnyEdge() bool }); ok {
		return edgeChecker.hasAnyEdge(), true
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

func (r *routedReadSet) addOne(pred ast.PredicateSym, store factstore.ReadOnlyFactStore, knownCounts map[ast.PredicateSym]int) (int, error) {
	if store == nil {
		return 0, fmt.Errorf("read-only predicate %s requires a non-nil store", pred)
	}
	if r.readOnly == nil {
		r.readOnly = make(map[ast.PredicateSym]routedRelation)
	}
	if _, exists := r.readOnly[pred]; exists {
		return 0, fmt.Errorf("read-only predicate %s is already owned by another store", pred)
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
	r.readOnly[pred] = routedRelation{store: store, rows: n, kind: routedRelationKnownCount}
	r.readOnlyTotal = saturatingAddInt(r.readOnlyTotal, n)
	return n, nil
}

func (r *routedReadSet) addMaterializedUnknown(pred ast.PredicateSym, store factstore.ReadOnlyFactStore) error {
	if store == nil {
		return fmt.Errorf("read-only predicate %s requires a non-nil store", pred)
	}
	if r.readOnly == nil {
		r.readOnly = make(map[ast.PredicateSym]routedRelation)
	}
	if _, exists := r.readOnly[pred]; exists {
		return fmt.Errorf("read-only predicate %s is already owned by another store", pred)
	}
	r.readOnly[pred] = routedRelation{store: store, kind: routedRelationMissingCount}
	return nil
}

func (r *routedReadSet) addVirtual(pred ast.PredicateSym, store factstore.ReadOnlyFactStore) error {
	if store == nil {
		return fmt.Errorf("virtual predicate %s requires a non-nil store", pred)
	}
	if r.readOnly == nil {
		r.readOnly = make(map[ast.PredicateSym]routedRelation)
	}
	if _, exists := r.readOnly[pred]; exists {
		return fmt.Errorf("read-only predicate %s is already owned by another store", pred)
	}
	r.readOnly[pred] = routedRelation{store: store, kind: routedRelationVirtual}
	return nil
}

func (r *routedReadSet) reserveVirtual(pred ast.PredicateSym) error {
	if r.readOnly == nil {
		r.readOnly = make(map[ast.PredicateSym]routedRelation)
	}
	if _, exists := r.readOnly[pred]; exists {
		return fmt.Errorf("read-only predicate %s is already owned by another store", pred)
	}
	r.readOnly[pred] = routedRelation{kind: routedRelationVirtual}
	return nil
}

func (r routedReadSet) relationKind(pred ast.PredicateSym) routedRelationKind {
	rel, ok := r.readOnly[pred]
	if !ok {
		return routedRelationMissing
	}
	return rel.kind
}

func (r routedReadSet) knownRowCount(pred ast.PredicateSym) (int, bool) {
	rel, ok := r.readOnly[pred]
	if !ok || rel.kind != routedRelationKnownCount {
		return 0, false
	}
	return rel.rows, true
}

func (r routedReadSet) isVirtual(pred ast.PredicateSym) bool {
	rel, ok := r.readOnly[pred]
	return ok && rel.kind == routedRelationVirtual
}

func (r routedReadSet) knownCounts() map[ast.PredicateSym]int {
	counts := make(map[ast.PredicateSym]int, len(r.readOnly))
	for pred, rel := range r.readOnly {
		if rel.kind == routedRelationKnownCount {
			counts[pred] = rel.rows
		}
	}
	return counts
}

func (r routedReadSet) store(writable factstore.FactStore) *RoutedFactStore {
	if writable == nil {
		panic("engine: RoutedFactStore requires a non-nil writable store")
	}
	return &RoutedFactStore{
		readOnly:      r.readOnly,
		readOnlyTotal: r.readOnlyTotal,
		writable:      writable,
	}
}

func (r routedReadSet) storeWithVirtualOverlay(writable factstore.FactStore, views map[ast.PredicateSym]factstore.ReadOnlyFactStore, budget *virtualAttemptBudget) (*RoutedFactStore, error) {
	store := r.store(writable)
	store.virtualBudget = budget
	if len(views) > 0 {
		store.virtualOverlay = make(map[ast.PredicateSym]factstore.ReadOnlyFactStore, len(views))
		for pred, view := range views {
			if err := store.bindVirtual(pred, view); err != nil {
				return nil, err
			}
		}
	}
	return store, nil
}
