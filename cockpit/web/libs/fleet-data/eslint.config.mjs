import nx from '@nx/eslint-plugin'
import baseConfig from '../../eslint.config.mjs'

export default [
  ...nx.configs['flat/angular'],
  ...nx.configs['flat/angular-template'],
  ...baseConfig,
  {
    files: ['**/*.ts'],
    rules: {
      '@nx/enforce-module-boundaries': [
        'error',
        {
          enforceBuildableLibDependency: true,
          // Secondary entry points live under src/lib/ (mapped via <entry>/ng-package.json) and
          // import primary classes (FleetModel, FleetRequestError, ...) from the primary entry
          // point so ng-packagr marks them external instead of duplicating them per bundle.
          allow: ['^@sneat/dev-console-fleet-data$'],
          depConstraints: [
            {
              sourceTag: '*',
              onlyDependOnLibsWithTags: ['*'],
            },
          ],
        },
      ],
      '@angular-eslint/directive-selector': [
        'error',
        {
          type: 'attribute',
          prefix: 'app',
          style: 'camelCase',
        },
      ],
      '@angular-eslint/component-selector': [
        'error',
        {
          type: 'element',
          prefix: 'app',
          style: 'kebab-case',
        },
      ],
    },
  },
  {
    // Every source file outside the primary entry point's own module graph belongs to a
    // secondary entry point (or is new and must be classified). A relative import of a module
    // that defines a class or InjectionToken of the primary would make ng-packagr inline a
    // second copy of it into the secondary bundle, so `instanceof` and DI break for consumers.
    // Those must come from '@sneat/dev-console-fleet-data'. Only the modules that define those classes and
    // tokens are exempt, so a pure primary module cannot pull them in by relative path either.
    files: ['**/src/**/*.ts'],
    ignores: [
      '**/*.spec.ts',
      '**/src/test-setup.ts',
      '**/src/index.ts',
      ...['fleet-client', 'fleet-model', 'fleet-store', 'session-key'].map(
        (name) => `**/src/lib/${name}.ts`,
      ),
    ],
    rules: {
      'no-restricted-imports': [
        'error',
        {
          patterns: [
            {
              regex:
                '^\\.\\.?(/.*)?/(fleet-model|fleet-client|fleet-store|session-key|index)(\\.(ts|js|mjs))?$|^\\.\\.?/?$',
              message:
                "Import the primary entry point's classes and tokens from '@sneat/dev-console-fleet-data', not by relative path, or the secondary bundle carries a second copy.",
            },
          ],
        },
      ],
      'no-restricted-syntax': [
        'error',
        {
          selector:
            "ImportExpression[source.value=/^\\..*(fleet-model|fleet-client|fleet-store|session-key|index)(\\.(ts|js|mjs))?$/]",
          message:
            "Import the primary entry point's classes and tokens from '@sneat/dev-console-fleet-data', not by relative path, or the secondary bundle carries a second copy.",
        },
      ],
    },
  },
  {
    files: ['**/*.html'],
    // Override or add rules here
    rules: {},
  },
]
