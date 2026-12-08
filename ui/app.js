import { syncFleet } from '/vms.js';

const form = document.querySelector('#enroll');
const target = document.querySelector('#target');
const button = form.querySelector('button');
const progress = document.querySelector('.progress');
const errorMessage = document.querySelector('#error');
const stage = document.querySelector('#stage');
const detail = document.querySelector('#detail');
const labels = {
  connecting: 'Connecting over SSH',
  preflight: 'Checking host requirements',
  packages: 'Preparing Incus packages',
  configure: 'Configuring storage and network',
  verify: 'Verifying Incus resources',
  ready: 'Incus runtime ready',
};
let refreshHandle;

function showError(message) {
  errorMessage.textContent = message;
  errorMessage.hidden = !message;
}

async function refresh() {
  const response = await fetch('/status');
  if (!response.ok) throw new Error('Could not read installer status.');
  const state = await response.json();
  syncFleet(state);
  document.querySelector('#demo').hidden = !state.demo;
  if (state.demo && !target.value) target.value = 'demo@server.example.com';
  if (state.target) {
    progress.hidden = false;
    const label = labels[state.stage] || 'Preparing host';
    stage.textContent = state.error ? `Failed · ${label}` : label;
    detail.textContent = state.error ? '' : state.detail || '';
  }
  showError(state.error);
  button.disabled = state.active;
  target.disabled = state.active;
  if (state.active) refreshHandle = setTimeout(checkStatus, 400);
}

async function checkStatus() {
  try {
    await refresh();
  } catch (error) {
    showError(error.message);
    refreshHandle = setTimeout(checkStatus, 1000);
  }
}

form.addEventListener('submit', async (event) => {
  event.preventDefault();
  clearTimeout(refreshHandle);
  const payload = new URLSearchParams(new FormData(form));
  button.disabled = true;
  showError('');
  try {
    const response = await fetch('/enroll', { method: 'POST', body: payload });
    if (!response.ok) throw new Error((await response.text()).trim());
    await checkStatus();
  } catch (error) {
    showError(error.message);
    button.disabled = false;
  }
});

void checkStatus();
