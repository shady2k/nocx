import { createDecorator, type Preview } from 'storybook-solidjs-vite'
import { bootstrapTheme, KNOWN_THEME_IDS } from '../src/renderers/theme-bootstrap'
import '../src/style.css'
import './preview.css'

function resolveTheme(choice: unknown): string {
  // `doop-storybook` discovers the dark palette by looking for a toolbar value
  // containing `dark`; expose an alias that selects the app's Tokyo Night.
  if (choice === 'dark') return 'tokyo-night'
  return typeof choice === 'string' && KNOWN_THEME_IDS.has(choice) ? choice : 'tokyo-night'
}

const withTheme = createDecorator((Story, context) => {
  bootstrapTheme(resolveTheme(context.globals.theme))
  return Story()
})

const preview: Preview = {
  decorators: [withTheme],
  initialGlobals: {
    theme: 'tokyo-night',
  },
  globalTypes: {
    theme: {
      name: 'Theme',
      description: 'nocx application theme',
      toolbar: {
        icon: 'mirror',
        items: [
          { value: 'tokyo-night', title: 'Tokyo Night', icon: 'mirror' },
          { value: 'dark', title: 'Tokyo Night (dark)', icon: 'moon' },
          { value: 'light', title: 'Light', icon: 'sun' },
          { value: 'graphite', title: 'Graphite', icon: 'circle' },
        ],
      },
    },
  },
  parameters: {
    layout: 'padded',
    controls: {
      expanded: true,
    },
  },
}

export default preview
