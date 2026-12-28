export interface PastedFile {
  name: string;
  type: string;
}

function baseName(line: string): string {
  const last = line.trim().split(/[\\/]/).pop() ?? '';
  try {
    return decodeURIComponent(last);
  } catch {
    return last;
  }
}

/**
 * Reports whether a paste that carries files should still go into the focused text field as text.
 * Spreadsheets and word processors add a picture of the copied text; the user wants the text. File
 * managers do the opposite and add the names or paths of the copied files as text.
 */
export function isTextPaste(text: string, files: PastedFile[], inTextField: boolean): boolean {
  if (!inTextField || !text.trim()) return false;
  if (!files.every((f) => f.type.startsWith('image/'))) return false;
  const names = new Set(files.map((f) => f.name));
  const lines = text.trim().split(/[\r\n]+/);
  return !lines.every((l) => names.has(l.trim()) || names.has(baseName(l)));
}
