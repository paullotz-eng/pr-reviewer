// The little client-side behaviour htmx doesn't cover: the Enter search,
// which PR is open, the edit toggle, the comment count and copy buttons.
// Everything else is rendered by the Go server.

const filters = () => document.getElementById('filters').elements;

// toggleTheme switches between light and dark mode, and remembers the choice.
function toggleTheme() {
  const theme = document.documentElement.dataset.theme === 'light' ? 'dark' : 'light';
  document.documentElement.dataset.theme = theme;
  localStorage.setItem('theme', theme);
}

// --- PR list ---

// reloadList refetches the PR list from GitHub: a search for query, or the
// default list when query is empty.
function reloadList(query) {
  filters().q.value = query;
  filters().searched.value = query;

  const message = document.createElement('p');
  message.className = 'empty padded';
  message.textContent = query ? `Searching GitHub for "${query}"…` : 'Loading…';
  document.getElementById('prs').replaceChildren(message);

  htmx.trigger('#reload', 'reload');
}

// Highlight the clicked PR, and tell the server, so it stays highlighted after
// the list is rendered again.
document.addEventListener('click', (event) => {
  const pr = event.target.closest('.pr');
  if (!pr) return;

  document.querySelectorAll('.pr.active').forEach((el) => el.classList.remove('active'));
  pr.classList.add('active');
  openKey = pr.dataset.key;
  const form = document.getElementById('filters');
  if (form) form.elements.open.value = openKey;
});

// My PRs has no filter form to tell the server, so the highlight is put back
// after each refresh of the list here.
let openKey = '';
document.addEventListener('htmx:afterSwap', (event) => {
  if (event.target.id !== 'prs' || !openKey) return;
  event.target.querySelector(`.pr[data-key="${CSS.escape(openKey)}"]`)?.classList.add('active');
});

// copyText copies a textarea's value or an element's text, and says so on the button.
function copyText(button, el) {
  const label = button.innerHTML;
  navigator.clipboard.writeText(el.value ?? el.textContent).then(
    () => { button.textContent = 'Copied'; },
    () => { button.textContent = 'Copy failed'; },
  );
  setTimeout(() => { button.innerHTML = label; updateCount(); }, 1500);
}

// --- Review comments ---

// toggleEdit switches a comment card between its preview and the textarea.
function toggleEdit(button) {
  const card = button.closest('.comment');
  const textarea = card.querySelector('textarea.edit');
  const view = card.querySelector('.view');

  const startEditing = textarea.hidden;
  textarea.hidden = !startEditing;
  view.hidden = startEditing;
  button.textContent = startEditing ? 'Done' : 'Edit';

  if (startEditing) {
    textarea.focus();
  } else if (card.hasAttribute('data-edited')) {
    // Show the exact text that will be posted.
    const body = document.createElement('div');
    body.className = 'body';
    body.textContent = textarea.value;
    view.replaceChildren(body);
  }
}

// markEdited flags a card as edited the first time its text changes.
function markEdited(textarea) {
  const card = textarea.closest('.comment');
  if (card.hasAttribute('data-edited')) return;

  card.setAttribute('data-edited', '');
  const status = card.querySelector('.status');
  if (!status.textContent) {
    status.innerHTML = '<span class="edited">edited</span>';
  }
}

// updateCount keeps "Submit review with N comments" in step with the ticked boxes.
function updateCount() {
  const form = document.querySelector('form#review');
  if (!form) return;

  const n = form.querySelectorAll('[name=pick]:checked').length;
  form.querySelector('.count').textContent = `${n} comment${n === 1 ? '' : 's'}`;
}

// copyForAgent copies the ticked comments of a self-review, as edited, as one
// prompt for a coding agent.
function copyForAgent(button) {
  const items = [...button.closest('form').querySelectorAll('.comment')]
    .filter((card) => card.querySelector('[name=pick]:checked'))
    .map((card, i) => `${i + 1}. ${card.dataset.location}\n${card.querySelector('textarea.edit').value.trim()}`);
  if (items.length === 0) return;

  const text = `Address these review comments on ${button.dataset.pr} (${button.dataset.url}). ` +
    'Check each against the code first, and tell me if one is wrong instead of applying it.\n\n' +
    items.join('\n\n') + '\n';
  copyText(button, { value: text });
}

document.addEventListener('change', (event) => {
  if (event.target.name === 'pick') updateCount();
});
document.addEventListener('htmx:afterSettle', updateCount);

// --- Screenshot carousel ---

// ← and → move through an issue test's screenshots, a approves the one shown,
// and r jumps to the note, where Enter rejects it with that note.
document.addEventListener('keydown', (event) => {
  const carousel = document.querySelector('.carousel');
  if (!carousel || event.metaKey || event.ctrlKey || event.altKey) return;

  const note = carousel.querySelector('input[name=note]');
  if (event.target === note) {
    if (event.key === 'Enter') {
      event.preventDefault();
      carousel.querySelector('button.reject').click();
    }
    return;
  }
  if (event.target.closest('input, textarea, select')) return;

  const click = (selector) => { event.preventDefault(); carousel.querySelector(selector)?.click(); };
  switch (event.key) {
    case 'ArrowLeft': click('[data-nav=prev]'); break;
    case 'ArrowRight': click('[data-nav=next]'); break;
    case 'a': click('button.approve'); break;
    case 'r': event.preventDefault(); note.focus(); break;
  }
});
