// A count with its noun: "1 table", "3 tables". Give the plural where adding an s does not make it.
export const countOf = (count: number, one: string, many = `${one}s`): string => `${count} ${count === 1 ? one : many}`;
