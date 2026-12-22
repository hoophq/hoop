// What the download says about its file before it is taken (YED-09). The
// stored configuration is written from data, so it has no comments and no
// anchors; a text the admin changed is the file as they typed it.
export function downloadNote(stored) {
  return stored
    ? 'Hoop keeps this configuration as data, so the file has no comments and no anchors. A block that repeats is written out each time.'
    : 'The file holds the text in the editor, with the changes you have not saved.'
}
