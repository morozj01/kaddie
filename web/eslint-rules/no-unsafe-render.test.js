// @vitest-environment node
import { RuleTester } from 'eslint';
import { afterAll, describe, it } from 'vitest';

import rule from './no-unsafe-render.js';

RuleTester.afterAll = afterAll;
RuleTester.describe = describe;
RuleTester.it = it;

const tester = new RuleTester({
  languageOptions: { ecmaVersion: 'latest', sourceType: 'module', parserOptions: { ecmaFeatures: { jsx: true } } },
});

const inShell = '/repo/web/src/views/Page.jsx';
const inObjectRef = '/repo/web/src/components/ObjectRef/ObjectRef.jsx';
const inAppLinkWindows = 'C:\\repo\\web\\src\\components\\AppLink\\AppLink.jsx';

tester.run('no-unsafe-render', rule, {
  valid: [
    { code: 'const x = <div>{text}</div>;', filename: inShell },
    { code: "import { useNavigate, Routes } from 'react-router-dom';", filename: inShell },
    { code: "import { Link } from './local';", filename: inShell },
    { code: "import { Link } from 'react-router-dom'; const x = <Link to='/' />;", filename: inObjectRef },
    { code: "import { NavLink } from 'react-router';", filename: inAppLinkWindows },
    { code: "const x = <a href='/'>home</a>;", filename: inObjectRef },
    { code: 'const x = <div dangerouslySetInnerHTML={{ __html: h }} />;', filename: inAppLinkWindows },
  ],
  invalid: [
    { code: 'const x = <div dangerouslySetInnerHTML={{ __html: h }} />;', filename: inShell, errors: [{ messageId: 'html' }] },
    { code: "const x = <a href='/'>home</a>;", filename: inShell, errors: [{ messageId: 'anchor' }] },
    { code: "const x = <a href='/' />;", filename: '/repo/web/src/components/Text/Text.jsx', errors: [{ messageId: 'anchor' }] },
    { code: "import { Link } from 'react-router-dom';", filename: inShell, errors: [{ messageId: 'link' }] },
    { code: "import { NavLink as N } from 'react-router';", filename: inShell, errors: [{ messageId: 'link' }] },
    {
      code: "import { Link, NavLink } from 'react-router-dom';",
      filename: inShell,
      errors: [{ messageId: 'link' }, { messageId: 'link' }],
    },
    { code: "const x = <a href='/' />;", filename: '/repo/web/src/components/ObjectRefs/X.jsx', errors: [{ messageId: 'anchor' }] },
  ],
});
