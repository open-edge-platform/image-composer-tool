import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import './index.css'
import App from './App.tsx'
import { AuthGate } from './auth/AuthGate'
import { AuthDebug } from './components/AuthDebug'

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    {/* Outside the gate on purpose: a sign-in that fails never renders App, and
        that is exactly when the diagnostic is needed. */}
    <AuthDebug />
    <AuthGate>
      <App />
    </AuthGate>
  </StrictMode>,
)
