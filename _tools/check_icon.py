import pefile

p = r'C:\Users\14552\Desktop\红果PC\dist\红果小剧场.exe'
pe = pefile.PE(p)
found = []
for e in pe.DIRECTORY_ENTRY_RESOURCE.entries:
    name = e.name
    rid = getattr(e, 'id', None)
    if name == 'RT_ICON' or rid == 3 or e.struct.Name == 3:
        for l in e.directory.entries:
            for r in l.directory.entries:
                if not hasattr(r, 'data') or not r.data:
                    continue
                data = pe.get_data(r.data.struct.OffsetToData, r.data.struct.Size)
                found.append((r.data.struct.Size, data))
print('icons found:', len(found), 'sizes:', [s for s, _ in found])
if found:
    size, data = max(found, key=lambda x: x[0])
    if data[:8] == b'\x89PNG\r\n\x1a\n':
        out = r'C:\Users\14552\Desktop\红果PC\screenshots\exe-icon-check.png'
        with open(out, 'wb') as f:
            f.write(data)
        print('saved PNG:', out)
    else:
        out = r'C:\Users\14552\Desktop\红果PC\screenshots\exe-icon-check.bin'
        with open(out, 'wb') as f:
            f.write(data)
        print('saved raw DIB:', out, 'first bytes:', data[:4].hex())
