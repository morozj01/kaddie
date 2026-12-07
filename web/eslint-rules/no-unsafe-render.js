const ALLOWED_DIRS = ['/src/components/ObjectRef/', '/src/components/AppLink/'];
const ROUTER_MODULES = new Set(['react-router', 'react-router-dom']);
const LINK_IMPORTS = new Set(['Link', 'NavLink']);

function isAllowed(filename) {
  const path = filename.replaceAll('\\', '/');
  return ALLOWED_DIRS.some((dir) => path.includes(dir));
}

/** @type {import('eslint').Rule.RuleModule} */
export default {
  meta: {
    type: 'problem',
    schema: [],
    messages: {
      html: 'dangerouslySetInnerHTML is banned: render text through components/Text.',
      anchor: 'JSX <a> is banned: build links with components/ObjectRef (content) or components/AppLink (fixed routes).',
      link: '{{name}} from {{module}} is banned here: use components/ObjectRef or components/AppLink.',
    },
  },
  create(context) {
    if (isAllowed(context.filename)) return {};
    return {
      JSXAttribute(node) {
        if (node.name.type === 'JSXIdentifier' && node.name.name === 'dangerouslySetInnerHTML') {
          context.report({ node, messageId: 'html' });
        }
      },
      JSXOpeningElement(node) {
        if (node.name.type === 'JSXIdentifier' && node.name.name === 'a') {
          context.report({ node, messageId: 'anchor' });
        }
      },
      ImportDeclaration(node) {
        if (!ROUTER_MODULES.has(node.source.value)) return;
        for (const spec of node.specifiers) {
          if (spec.type === 'ImportSpecifier' && LINK_IMPORTS.has(spec.imported.name ?? spec.imported.value)) {
            context.report({
              node: spec,
              messageId: 'link',
              data: { name: spec.imported.name ?? spec.imported.value, module: node.source.value },
            });
          }
        }
      },
    };
  },
};
