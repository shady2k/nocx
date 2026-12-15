import tseslint from 'typescript-eslint'
import { panePageRules, PAGE_GATE_RULE_IDS } from './lint-fixtures/pane-page-rules.mjs'

// Keeping the UI Kit in a dedicated pass protects these rules while the
// regular lint pass still honors existing targeted suppressions.
export default [
  {
    files: ['src/**/*.{ts,tsx}'],
    ignores: [
      '**/*.test.{ts,tsx}',
      '**/*.spec.{ts,tsx}',
      '**/*.stories.{ts,tsx}',
      'src/test-support/**',
      'src/generated/**',
    ],
    linterOptions: { noInlineConfig: true },
    languageOptions: {
      parser: tseslint.parser,
      parserOptions: { project: './tsconfig.json', tsconfigRootDir: import.meta.dirname },
    },
    plugins: { nocx: { rules: panePageRules } },
    rules: Object.fromEntries(PAGE_GATE_RULE_IDS.map((id) => [id, 'error'])),
  },
]
