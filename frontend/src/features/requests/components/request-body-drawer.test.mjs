import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';

// The drawer adjusts its state while rendering on open/close transitions. These checks pin which transition
// clears the body: clearing on close blanks the exit animation, and following the cached request while closed
// brings the previous body back, to flash under the next request's header on reopen.
const source = readFileSync(new URL('./request-body-drawer.tsx', import.meta.url), 'utf8');
const ast = ts.createSourceFile('request-body-drawer.tsx', source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);

function find(node, predicate) {
  if (predicate(node)) return node;
  return ts.forEachChild(node, (child) => find(child, predicate));
}

function findAll(node, predicate, found = []) {
  if (predicate(node)) found.push(node);
  // forEachChild stops at the first truthy return, so the callback must return nothing.
  ts.forEachChild(node, (child) => void findAll(child, predicate, found));
  return found;
}

const callsOf = (node, name) =>
  findAll(node, (n) => ts.isCallExpression(n) && n.expression.getText(ast) === name).map((n) => n.getText(ast));

// The condition of the innermost `if` enclosing node.
function enclosingIf(node) {
  for (let parent = node.parent; parent; parent = parent.parent) {
    if (ts.isIfStatement(parent)) return parent.expression.getText(ast);
  }
  return null;
}

const transition = find(
  ast,
  (n) => ts.isIfStatement(n) && n.expression.getText(ast) === 'open !== prevOpen || initialRequestId !== prevInitialRequestId'
);
assert.ok(transition, 'the open/close transition block must stay in request-body-drawer.tsx');

test('closing leaves the body in place for the exit animation', () => {
  for (const call of findAll(transition, (n) => ts.isCallExpression(n) && n.expression.getText(ast) === 'setDisplayedRequest')) {
    assert.equal(enclosingIf(call), 'isOpening', `${call.getText(ast)} may only run when the drawer opens`);
  }
  for (const call of findAll(transition, (n) => ts.isCallExpression(n) && n.expression.getText(ast) === 'setCanRenderBody')) {
    assert.equal(enclosingIf(call), 'open', `${call.getText(ast)} may only run while the drawer is open`);
  }
});

test('reopening starts from an empty body', () => {
  const opening = find(transition, (n) => ts.isIfStatement(n) && n.expression.getText(ast) === 'isOpening');
  assert.ok(opening, 'the opening branch must stay inside the transition block');
  assert.deepEqual(callsOf(opening, 'setDisplayedRequest'), ['setDisplayedRequest(null)']);
});

test('the fetched request is followed only while the drawer is open', () => {
  const follows = findAll(ast, (n) => ts.isCallExpression(n) && n.getText(ast) === 'setDisplayedRequest(request)');
  assert.equal(follows.length, 1);
  assert.equal(enclosingIf(follows[0]), 'open && request && request !== displayedRequest');
});
