import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import { ErrorBoundary } from "./components/ErrorBoundary";
import { preloadFor } from "./lib/preload";
import { readViewState } from "./lib/viewstate";
import "./styles/tokens.css";
import "./styles/base.css";
import "./styles/components.css";
import "./styles/pages.css";

const container = document.getElementById("root");
if (!container) throw new Error("#root is missing from the shell");

preloadFor(readViewState().panel);

createRoot(container).render(
  <StrictMode>
    <ErrorBoundary>
      <App />
    </ErrorBoundary>
  </StrictMode>,
);
