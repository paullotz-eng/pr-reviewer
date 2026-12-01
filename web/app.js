// The little client-side state htmx doesn't cover: which PR is open, the Enter
// search, and the edit toggle. Everything else is rendered by the Go server.

// reloadList refetches the PR list from GitHub: a search for q, or the default list.
function reloadList(q) {
  const f = document.getElementById('filters');
  f.elements.q.value = f.elements.searched.value = q;
  const msg = document.createElement('p');
  msg.className = 'empty'; msg.style.padding = '16px';
  msg.textContent = q ? `Searching GitHub for "${q}"…` : 'Loading…';
  document.getElementById('prs').replaceChildren(msg);
  htmx.trigger('#reload', 'reload');
}

// Highlight the clicked PR, and tell the server so it stays highlighted after a list refresh.
document.addEventListener('click', (e) => {
  const pr = e.target.closest('.pr');
  if (!pr) return;
  document.querySelectorAll('.pr.active').forEach(el => el.classList.remove('active'));
  pr.classList.add('active');
  document.getElementById('filters').elements.open.value = pr.dataset.key;
});

function toggleEdit(btn) {
  const card = btn.closest('.comment');
  const ta = card.querySelector('textarea.edit'), view = card.querySelector('.view');
  const editing = ta.hidden;
  ta.hidden = !editing; view.hidden = editing;
  btn.textContent = editing ? 'Done' : 'Edit';
  if (editing) { ta.focus(); return; }
  if (card.hasAttribute('data-edited')) { // show the exact text that will be posted
    const body = document.createElement('div');
    body.className = 'body'; body.textContent = ta.value;
    view.replaceChildren(body);
  }
}

function markEdited(ta) {
  const card = ta.closest('.comment');
  if (card.hasAttribute('data-edited')) return;
  card.setAttribute('data-edited', '');
  const status = card.querySelector('.status');
  if (!status.textContent) status.innerHTML = '<span class="edited">edited</span>';
}

// Keep "Submit review with N comments" in step with the ticked boxes.
function updateCount() {
  const form = document.querySelector('form#review');
  if (!form) return;
  const n = form.querySelectorAll('[name=pick]:checked').length;
  form.querySelector('.count').textContent = `${n} comment${n === 1 ? '' : 's'}`;
}
document.addEventListener('change', (e) => { if (e.target.name === 'pick') updateCount(); });
document.addEventListener('htmx:afterSettle', updateCount);
