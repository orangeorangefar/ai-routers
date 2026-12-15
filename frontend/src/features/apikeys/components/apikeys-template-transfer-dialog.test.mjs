import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';

// The dialog resets its form while rendering and then fills the first eligible project when none is set. A
// fill in the same pass as the reset reads the target from before the reset, so on import it replaced the
// selected project with the first active one.
const source = readFileSync(new URL('./apikeys-template-transfer-dialog.tsx', import.meta.url), 'utf8');
const ast = ts.createSourceFile('dialog.tsx', source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);

function findAll(node, predicate, found = []) {
  if (predicate(node)) found.push(node);
  ts.forEachChild(node, (child) => void findAll(child, predicate, found));
  return found;
}

const isCall = (text) => (n) => ts.isCallExpression(n) && n.getText(ast) === text;

test('import starts from the selected project', () => {
  const resets = findAll(ast, (n) => ts.isCallExpression(n) && n.getText(ast).startsWith('setTargetProjectID(mode ==='));
  assert.equal(resets.length, 1);
  assert.equal(resets[0].getText(ast), "setTargetProjectID(mode === 'import' ? selectedProjectId ?? '' : '')");
});

test('the first eligible project is filled only after the reset has landed', () => {
  const fills = findAll(ast, isCall('setTargetProjectID(availableProjects[0].id)'));
  assert.equal(fills.length, 1, 'one fill of the first eligible project');

  const reset = findAll(ast, (n) => ts.isIfStatement(n) && findAll(n.thenStatement, isCall('setPrevResetSource({ mode, open, selectedProjectId, template })')).length > 0);
  assert.equal(reset.length, 1, 'one reset block');
  assert.ok(reset[0].elseStatement, 'the fill must be the else branch of the reset');
  assert.equal(findAll(reset[0].elseStatement, isCall('setTargetProjectID(availableProjects[0].id)')).length, 1);
  assert.equal(findAll(reset[0].thenStatement, isCall('setTargetProjectID(availableProjects[0].id)')).length, 0);
});
