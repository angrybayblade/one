const panel = document.querySelector('#fleet');
const createForm = document.querySelector('#create-vm');
const keyField = document.querySelector('#key-field');
const keyInput = document.querySelector('#public-key');
const refreshButton = document.querySelector('#refresh-vms');
const empty = document.querySelector('#vm-empty');
const errorMessage = document.querySelector('#vm-error');
const notice = document.querySelector('#vm-notice');
const list = document.querySelector('#vm-list');
let target = '';
let busy = false;

function show(element, message) {
  element.textContent = message;
  element.hidden = !message;
}

function makeButton(label, action, handler) {
  const button = document.createElement('button');
  button.type = 'button';
  button.textContent = label;
  button.className = action === 'delete' ? 'secondary danger' : 'secondary';
  button.addEventListener('click', handler);
  return button;
}

function render(vms) {
  empty.hidden = vms.length > 0;
  list.replaceChildren(...vms.map((vm) => {
    const row = document.createElement('li');
    row.className = 'vm-row';
    const header = document.createElement('div');
    header.className = 'vm-header';
    const name = document.createElement('strong');
    name.textContent = vm.name;
    const state = document.createElement('span');
    state.className = vm.state === 'running' ? 'vm-state running' : 'vm-state';
    state.textContent = vm.state;
    header.append(name, state);

    const ssh = document.createElement('div');
    ssh.className = 'vm-ssh';
    const command = document.createElement('input');
    command.readOnly = true;
    command.setAttribute('aria-label', `SSH command for ${vm.name}`);
    command.value = vm.ssh_command;
    const copy = makeButton('Copy SSH', 'copy', async () => {
      try {
        await navigator.clipboard.writeText(command.value);
        show(notice, `SSH command for ${vm.name} copied.`);
        copy.textContent = 'Copied';
        setTimeout(() => { copy.textContent = 'Copy SSH'; }, 1200);
      } catch {
        command.select();
        show(notice, 'SSH command selected. Use your keyboard to copy it.');
      }
    });
    ssh.append(command, copy);

    const actions = document.createElement('div');
    actions.className = 'vm-actions';
    const powerAction = vm.state === 'stopped' ? 'start' : 'stop';
    actions.append(makeButton(powerAction === 'start' ? 'Start' : 'Stop', powerAction,
      () => operate(powerAction, vm.name)));
    actions.append(makeButton('Delete', 'delete', () => {
      if (confirm(`Delete ${vm.name} and its disk?`)) void operate('delete', vm.name);
    }));
    row.append(header, ssh, actions);
    return row;
  }));
}

async function getVMs(path, options) {
  const response = await fetch(path, options);
  if (!response.ok) throw new Error((await response.text()).trim());
  return response.json();
}

function setBusy(value) {
  busy = value;
  for (const button of panel.querySelectorAll('button')) button.disabled = value;
}

async function operate(action, name = '', body = undefined) {
  if (busy || !target) return;
  const operationTarget = target;
  setBusy(true);
  show(errorMessage, '');
  const messages = { list: 'Loading VMs…', create: 'Creating VM. First image download may take a few minutes…',
    start: `Starting ${name}…`, stop: `Stopping ${name}…`, delete: `Deleting ${name}…` };
  show(notice, messages[action]);
  const path = name ? `/vms/${encodeURIComponent(name)}/${action}` : '/vms';
  try {
    const vms = await getVMs(path, action === 'list' ? undefined : { method: 'POST', body });
    if (operationTarget !== target) return;
    render(vms);
    show(notice, '');
    if (action === 'create') createForm.elements.name.value = '';
  } catch (error) {
    if (operationTarget !== target) return;
    show(notice, '');
    show(errorMessage, error.message);
    if (action !== 'list') {
      try {
        const vms = await getVMs('/vms');
        if (operationTarget === target) render(vms);
      } catch {
        // Keep the operation error visible. The operator can refresh the inventory.
      }
    }
  } finally {
    setBusy(false);
    if (target && target !== operationTarget) void operate('list');
  }
}

export function syncFleet(state) {
  keyField.hidden = state.demo;
  keyInput.required = !state.demo;
  const readyTarget = state.stage === 'ready' && !state.active && !state.error ? state.target : '';
  panel.hidden = !readyTarget;
  if (readyTarget === target) return;
  target = readyTarget;
  list.replaceChildren();
  empty.hidden = true;
  if (target) void operate('list');
}

refreshButton.addEventListener('click', () => void operate('list'));
createForm.addEventListener('submit', (event) => {
  event.preventDefault();
  void operate('create', '', new URLSearchParams(new FormData(createForm)));
});
