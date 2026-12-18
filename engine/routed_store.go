package engine

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

type RoutedFactStore struct {
	readOnly      map[ast.PredicateSym]factstore.ReadOnlyFactStore
	readOnlyTotal int
	writable      factstore.FactStore
}

var _ factstore.FactStore = (*RoutedFactStore)(nil)

func (s *RoutedFactStore) GetFacts(query ast.Atom, fn func(ast.Atom) error) error {
	if ro, ok := s.readOnly[query.Predicate]; ok {
		if ro == nil {
			return nil
		}
		return ro.GetFacts(query, fn)
	}
	if s.writable == nil {
		return nil
	}
	return s.writable.GetFacts(query, fn)
}

func (s *RoutedFactStore) Contains(a ast.Atom) bool {
	if ro, ok := s.readOnly[a.Predicate]; ok {
		if ro == nil {
			return false
		}
		return ro.Contains(a)
	}
	if s.writable == nil {
		return false
	}
	return s.writable.Contains(a)
}

func (s *RoutedFactStore) Add(a ast.Atom) bool {
	if _, ok := s.readOnly[a.Predicate]; ok {
		return false
	}
	if s.writable == nil {
		return false
	}
	return s.writable.Add(a)
}

func (s *RoutedFactStore) Merge(other factstore.ReadOnlyFactStore) {
	if other == nil || s.writable == nil {
		return
	}
	for _, pred := range other.ListPredicates() {
		if _, ok := s.readOnly[pred]; ok {
			continue
		}
		_ = other.GetFacts(ast.NewQuery(pred), func(atom ast.Atom) error {
			s.writable.Add(atom)
			return nil
		})
	}
}

func (s *RoutedFactStore) EstimateFactCount() int {
	if s.writable == nil {
		return s.readOnlyTotal
	}
	return s.readOnlyTotal + s.writable.EstimateFactCount()
}

func (s *RoutedFactStore) ListPredicates() []ast.PredicateSym {
	seen := make(map[ast.PredicateSym]struct{}, len(s.readOnly))
	preds := make([]ast.PredicateSym, 0, len(s.readOnly))
	for pred := range s.readOnly {
		seen[pred] = struct{}{}
		preds = append(preds, pred)
	}
	if s.writable != nil {
		for _, pred := range s.writable.ListPredicates() {
			if _, ok := seen[pred]; !ok {
				seen[pred] = struct{}{}
				preds = append(preds, pred)
			}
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
	readOnly      map[ast.PredicateSym]factstore.ReadOnlyFactStore
	readOnlyTotal int
}

func newRoutedReadSet() routedReadSet {
	return routedReadSet{
		readOnly: make(map[ast.PredicateSym]factstore.ReadOnlyFactStore),
	}
}

func (r *routedReadSet) add(store factstore.ReadOnlyFactStore, preds map[ast.PredicateSym]struct{}, knownCounts map[ast.PredicateSym]int) (map[ast.PredicateSym]int, error) {
	perPred := make(map[ast.PredicateSym]int, len(preds))
	for pred := range preds {
		n, err := r.addOne(pred, store, knownCounts)
		if err != nil {
			return nil, err
		}
		perPred[pred] = n
	}
	return perPred, nil
}

func (r *routedReadSet) addOne(pred ast.PredicateSym, store factstore.ReadOnlyFactStore, knownCounts map[ast.PredicateSym]int) (int, error) {
	if _, exists := r.readOnly[pred]; exists {
		return 0, fmt.Errorf("read-only predicate %s is already owned by another store", pred)
	}
	n := 0
	if count, known := knownCounts[pred]; known {
		n = count
	} else if store != nil {
		_ = store.GetFacts(ast.NewQuery(pred), func(ast.Atom) error {
			n++
			return nil
		})
	}
	r.readOnly[pred] = store
	r.readOnlyTotal += n
	return n, nil
}

func (r *routedReadSet) addKnown(pred ast.PredicateSym, store factstore.ReadOnlyFactStore, count int) error {
	if _, exists := r.readOnly[pred]; exists {
		return fmt.Errorf("read-only predicate %s is already owned by another store", pred)
	}
	r.readOnly[pred] = store
	r.readOnlyTotal += count
	return nil
}

func (r routedReadSet) clone() routedReadSet {
	return routedReadSet{
		readOnly:      maps.Clone(r.readOnly),
		readOnlyTotal: r.readOnlyTotal,
	}
}

func (r routedReadSet) validateProgram(info *mangleanalysis.ProgramInfo) error {
	if info == nil || len(r.readOnly) == 0 {
		return nil
	}
	for _, clause := range info.Rules {
		if _, routed := r.readOnly[clause.Head.Predicate]; routed {
			return fmt.Errorf("clause head %s targets read-only routed predicate", clause.Head.Predicate)
		}
	}
	return nil
}

func (r routedReadSet) store(writable factstore.FactStore) *RoutedFactStore {
	return &RoutedFactStore{
		readOnly:      r.readOnly,
		readOnlyTotal: r.readOnlyTotal,
		writable:      writable,
	}
}

func addRuleFactsToReadSet(reads *routedReadSet, ruleFacts factstore.ReadOnlyFactStore, ruleFactCounts map[ast.PredicateSym]int) error {
	for pred, count := range ruleFactCounts {
		if err := reads.addKnown(pred, ruleFacts, count); err != nil {
			return err
		}
	}
	if ruleFacts != nil {
		for _, pred := range ruleFacts.ListPredicates() {
			if _, already := ruleFactCounts[pred]; already {
				continue
			}
			if _, err := reads.addOne(pred, ruleFacts, nil); err != nil {
				return err
			}
		}
	}
	return nil
}
