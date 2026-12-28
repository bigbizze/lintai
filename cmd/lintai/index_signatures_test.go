package main

import (
	"slices"
	"testing"
)

// CA-358-01. Exercise both structural walks through actual assertion targets
// and exported signatures. A codec-produced value has no assertion site.
func TestIndexSignatureWalks(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"lintai.toml": "[rules]\nentries = ['lintai-rules/index.ts']\n",
		"lintai-rules/index.ts": `export default {
  id: "index-walks", versionValue: 1, reportPredicates: ["finding"],
  programValue: {__lintaiKind: "fragment", text: ` + "`" + `
    Decl finding(Fn, Name).
    Decl leaks(T).
    finding(Fn, Name) :- ts.fn(Fn, _, Name), ts.fn_signature(Fn, Sig),
      ts.signature_param(Sig, _, T), ts.type_index(T, K, V), ts.type_kind(K, /symbol),
      ts.type_kind(V, /number), ts.type_child(T, K), ts.type_child_public(T, K).
    leaks(T) :- ts.type_kind(T, /any).
    leaks(T) :- ts.type_child_public(T, C), leaks(C).
    finding(Fn, Name) :- ts.fn(Fn, _, Name), ts.site_owner(S, Fn),
      ts.type_assertion_target(S, T), ts.type_contains(T, C), ts.type_named(C, _, "Brand").
    finding(Fn, Name) :- ts.fn(Fn, _, Name), ts.fn_exported(Fn),
      ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T), leaks(T).
  ` + "`" + `},
  messageFn: row => row.Name
};`,
		"src/index.ts": `
interface Brand { readonly token: string }
type Registry = { [key: string]: Brand }
interface Directory { readonly [key: string]: Brand }
class PinMap { [key: string]: Brand }
export function direct(raw: unknown) { return raw as { [key: string]: Brand } }
export function alias(raw: unknown) { return raw as Registry }
export function named(raw: unknown) { return raw as Directory }
export function intersection(raw: unknown) { return raw as ({ [k: string]: Brand } & { id: string }) }
export function nested(raw: unknown) { return raw as { nested: { [k: string]: Brand } } }
export function readonlyIndex(raw: unknown) { return raw as { readonly [k: string]: Brand } }
export function numeric(raw: unknown) { return raw as { [k: number]: Brand } }
export function template(raw: unknown) { return raw as { [k: ` + "`p_${string}`" + `]: Brand } }
export function classIndex(raw: unknown) { return raw as PinMap }

export function keyProbe(input: { [k: symbol]: number }) {}
type Bag = { [k: string]: ReturnType<typeof JSON.parse> }
interface MixedLeak { (): void; [k: string]: any }
export function exposed(input: { [k: string]: any }) {}
export function indirect(input: { data: Bag }) {}
export function callable(input: MixedLeak) {}
export function intersectionAny(input: { id: string } & { [k: string]: any }) {}
export function readonlyAny(input: { readonly [k: string]: any }) {}
export function templateAny(input: { [k: ` + "`k_${string}`" + `]: any }) {}

interface Tree { [key: string]: Tree }
declare const codec: { parse(raw: unknown): Brand }
export function decode(raw: unknown): Registry { return { pin: codec.parse(raw) } }
export function ordinary(raw: unknown) { return raw as { [k: string]: string } }
export function numbers(raw: unknown) { return raw as { readonly [k: number]: number } }
export function safe(input: { [k: string]: string }) {}
export function recursive(input: Tree) {}
export function use(input: Registry): Brand { return input.pin }
`,
	})
	got := checkLabels(t, root, exitViolations)
	slices.Sort(got)
	want := []string{
		"alias", "callable", "classIndex", "direct", "exposed", "indirect",
		"intersection", "intersectionAny", "keyProbe", "named", "nested", "numeric",
		"readonlyAny", "readonlyIndex", "template", "templateAny",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("findings %v, want %v", got, want)
	}
}
