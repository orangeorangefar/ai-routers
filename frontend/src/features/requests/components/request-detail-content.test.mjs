import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';

// The backend returns no channel to users without system channel access (commercial tenants included), so
// every channel field of the request detail must be left out for them instead of reading "unknown".
const source = readFileSync(new URL('./request-detail-content.tsx', import.meta.url), 'utf8');
const ast = ts.createSourceFile('request-detail-content.tsx', source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);

function findAll(node, predicate, found = []) {
  if (predicate(node)) found.push(node);
  ts.forEachChild(node, (child) => void findAll(child, predicate, found));
  return found;
}

function gatedByChannelAccess(node) {
  for (let parent = node.parent; parent; parent = parent.parent) {
    if (
      ts.isBinaryExpression(parent) &&
      parent.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken &&
      parent.left.getText(ast) === 'canViewChannels'
    ) {
      return true;
    }
  }
  return false;
}

test('channel fields render only with channel access', () => {
  const labels = findAll(ast, (n) => ts.isCallExpression(n) && n.getText(ast) === "t('requests.columns.channel')");
  assert.equal(labels.length, 2, 'the overview field and the execution field');
  for (const label of labels) {
    const line = ast.getLineAndCharacterOfPosition(label.getStart(ast)).line + 1;
    assert.ok(gatedByChannelAccess(label), `the channel field at line ${line} must sit under canViewChannels &&`);
  }
});

test('execution cards drop the channel column without channel access', () => {
  assert.match(source, /canViewChannels \? 'sm:grid-cols-5' : 'sm:grid-cols-4'/);
});
