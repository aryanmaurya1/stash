/** Text handed over by the operating system's share menu, waiting to be saved as a new entry. */
export interface SharedText {
  title: string;
  body: string;
  /** Files were shared too, but could not be kept because nobody was signed in. */
  files: boolean;
}

/** Reads shared text from the page the server sends to a signed-out user, or from the page URL. */
export function readSharedText(doc: Document, params: URLSearchParams): SharedText {
  const block = doc.getElementById('stash-shared');
  if (block) {
    try {
      const data = JSON.parse(block.textContent || '{}');
      return {
        title: String(data.title || ''),
        body: String(data.body || ''),
        files: Boolean(data.files),
      };
    } catch {
      // fall through to the URL
    }
  }
  return {
    title: (params.get('shared_title') || '').trim().slice(0, 200),
    body: [params.get('shared_text'), params.get('shared_url')]
      .map((s) => (s || '').trim())
      .filter(Boolean)
      .join('\n'),
    files: false,
  };
}

/** Explains the outcome of a share that the server saved, or returns '' if there is nothing to say. */
export function shareResultMessage(result: string | null, maxUploadMB: number): string {
  switch (result) {
    case 'partial':
      return `Not everything you shared was saved: some files did not fit in the ${maxUploadMB} MB upload limit.`;
    case 'too_large':
      return `Nothing was saved: what you shared is over the ${maxUploadMB} MB upload limit.`;
    case 'files_lost':
      return 'The files you shared were not saved, because you were signed out. Please share them again.';
    case 'failed':
      return 'What you shared could not be saved. Please share it again.';
    default:
      return '';
  }
}
