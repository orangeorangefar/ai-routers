import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';

// Runs the drawer's span selection rule itself: reopening the drawer on another trace must show that trace's
// span even while the previous trace's pick is still in state.
const source = readFileSync(new URL('./trace-drawer.tsx', import.meta.url), 'utf8');
const ast = ts.createSourceFile('trace-drawer.tsx', source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
const helperNode = ast.statements.find(
  (node) => ts.isFunctionDeclaration(node) && node.name?.text === 'resolveSpanSelection'
);
assert.ok(helperNode, 'resolveSpanSelection must stay a top-level function in trace-drawer.tsx');
const { outputText } = ts.transpileModule(`export ${helperNode.getText(ast)}`, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2023 },
});
const { resolveSpanSelection } = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`);

const span = (id) => ({ id });
const traceA = { requestSpans: [span('a-req')], responseSpans: [span('a-res')] };
const traceB = { requestSpans: [span('b-req')], responseSpans: [span('b-res')] };

test('a pick made in another trace gives way to this trace first span', () => {
  const pickedInA = { traceId: 'A', trace: traceA, span: traceA.responseSpans[0], type: 'response' };
  const shown = resolveSpanSelection(pickedInA, 'B', traceB);
  assert.equal(shown.span.id, 'b-req');
  assert.equal(shown.trace, traceB);
  assert.equal(shown.type, 'request');
});

test('while the other trace loads nothing is shown, not the stale pick', () => {
  const pickedInA = { traceId: 'A', trace: traceA, span: traceA.requestSpans[0], type: 'request' };
  assert.equal(resolveSpanSelection(pickedInA, 'B', null), null);
});

test('a pick in the trace on screen is kept', () => {
  const pickedInA = { traceId: 'A', trace: traceA, span: traceA.responseSpans[0], type: 'response' };
  assert.equal(resolveSpanSelection(pickedInA, 'A', traceA), pickedInA);
});

test('a trace without request spans starts on its first response span', () => {
  const shown = resolveSpanSelection(null, 'C', { requestSpans: [], responseSpans: [span('c-res')] });
  assert.equal(shown.span.id, 'c-res');
  assert.equal(shown.type, 'response');
  assert.equal(resolveSpanSelection(null, 'D', { requestSpans: [], responseSpans: [] }), null);
});
