import React from 'react';
import ReactDOM from 'react-dom/client';
import { App } from './App';
import './styles/fonts.css';
import './index.css';
import { getDesktopPlatform } from './lib/bridge';
import { installEnteredMarks } from './lib/motion';
import { installAutoHideScrollbars } from './lib/scrollbars';

const plat = getDesktopPlatform();
if (plat === 'linux' || plat === 'windows') document.documentElement.setAttribute('data-platform', plat);
installEnteredMarks();
installAutoHideScrollbars();

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <App />
  </React.StrictMode>,
);
