export function SearchBox({ onSearch }: { onSearch: (species: string) => void }) {
  let timer: number | undefined;
  // Wait until typing pauses before asking the server.
  const debounced = (value: string) => {
    window.clearTimeout(timer);
    timer = window.setTimeout(() => onSearch(value.trim().toLowerCase()), 300);
  };
  return <input placeholder="Search by species" onChange={(e) => debounced(e.target.value)} />;
}
