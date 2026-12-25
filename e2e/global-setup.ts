import preflight from './preflight'
import { buildStand } from './stand'

export default function globalSetup(): void {
  preflight()
  buildStand()
}
