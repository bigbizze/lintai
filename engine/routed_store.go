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
	writable      factstore.FactStore
	// counts holds successful Add calls per non-internal writable predicate.
	// Nil disables counting.
	counts map[ast.PredicateSym]int
}

var _ factstore.FactStore = (*RoutedFactStore)(nil)

func (s *RoutedFactStore) GetFacts(query ast.Atom, fn func(ast.Atom) error) error {
	if rel, ok := s.readOnly[query.Predicate]; ok {
		return rel.store.GetFacts(query, fn)
	}
	return s.writable.GetFacts(query, fn)
}

func (s *RoutedFactStore) Contains(a ast.Atom) bool {
	if rel, ok := s.readOnly[a.Predicate]; ok {
		return rel.store.Contains(a)
	}
	return s.writable.Contains(a)
}

func (s *RoutedFactStore) Add(a ast.Atom) bool {
	if _, ok := s.readOnly[a.Predicate]; ok {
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
		if _, ok := s.readOnly[pred]; ok {
			continue
		}
		_ = other.GetFacts(ast.NewQuery(pred), func(atom ast.Atom) error {
			s.addWritable(atom)
			return nil
		})
	}
}

func (s *RoutedFactStore) EstimateFactCount() int {
	return s.readOnlyTotal + s.writable.EstimateFactCount()
}

func (s *RoutedFactStore) ListPredicates() []ast.PredicateSym {
	writablePreds := s.writable.ListPredicates()
	preds := make([]ast.PredicateSym, 0, len(s.readOnly)+len(writablePreds))
	for pred := range s.readOnly {
		preds = append(preds, pred)
	}
	for _, pred := range writablePreds {
		if _, ok := s.readOnly[pred]; !ok {
			preds = append(preds, pred)
		}
	}
	slices.SortFunc(preds, comparePredicateSym)
	return preds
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
	r.readOnly[pred] = routedRelation{store: store, rows: n}
	r.readOnlyTotal += n
	return n, nil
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
