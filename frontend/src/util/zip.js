/* eslint-disable */
const MAX16 = 0xffff;
const MAX32 = 0xffffffff;

class Crc32 {
  constructor() {
    this.crc = -1;
  }

  append(data) {
    let crc = this.crc | 0;
    const table = this.table;
    for (let offset = 0, len = data.length | 0; offset < len; offset++) {
      crc = (crc >>> 8) ^ table[(crc ^ data[offset]) & 0xff];
    }
    this.crc = crc;
  }

  get() {
    return ~this.crc;
  }
}
Crc32.prototype.table = (() => {
  let i;
  let j;
  let t;
  const table = [];
  for (i = 0; i < 256; i++) {
    t = i;
    for (j = 0; j < 8; j++) {
      t = t & 1 ? (t >>> 1) ^ 0xedb88320 : t >>> 1;
    }
    table[i] = t;
  }
  return table;
})();

const getDataHelper = (byteLength) => {
  const uint8 = new Uint8Array(byteLength);
  return {
    array: uint8,
    view: new DataView(uint8.buffer),
  };
};

const pump = (zipObj) =>
  zipObj.reader.read().then((chunk) => {
    if (chunk.done) return zipObj.writeFooter();
    const outputData = chunk.value;
    zipObj.crc.append(outputData);
    zipObj.uncompressedLength += outputData.length;
    zipObj.compressedLength += outputData.length;
    zipObj.ctrl.enqueue(outputData);
  });

/**
 * [createWriter description]
 * @param  {Object} underlyingSource [description]
 * @return {Boolean}                  [description]
 */
function createWriter(underlyingSource) {
  const files = Object.create(null);
  const filenames = [];
  const encoder = new TextEncoder();
  let offset = 0;
  let activeZipIndex = 0;
  let ctrl;
  let activeZipObject, closed;

  function next() {
    activeZipIndex++;
    activeZipObject = files[filenames[activeZipIndex]];
    if (activeZipObject) processNextChunk();
    else if (closed) closeZip();
  }

  const zipWriter = {
    enqueue(fileLike) {
      if (closed)
        throw new TypeError(
          "Cannot enqueue a chunk into a readable stream that is closed or has been requested to be closed",
        );

      let name = fileLike.name.trim();
      const date = new Date(typeof fileLike.lastModified === "undefined" ? Date.now() : fileLike.lastModified);

      if (fileLike.directory && !name.endsWith("/")) name += "/";
      if (files[name]) throw new Error("File already exists.");

      const nameBuf = encoder.encode(name);
      filenames.push(name);

      const zipObject = (files[name] = {
        level: 0,
        ctrl,
        directory: !!fileLike.directory,
        nameBuf,
        comment: encoder.encode(fileLike.comment || ""),
        compressedLength: 0,
        uncompressedLength: 0,
        writeHeader() {
          const header = getDataHelper(26);
          const data = getDataHelper(30 + nameBuf.length);

          zipObject.offset = offset;
          zipObject.header = header;
          if (zipObject.level !== 0 && !zipObject.directory) {
            header.view.setUint16(4, 0x0800);
          }
          header.view.setUint32(0, 0x14000808);
          header.view.setUint16(6, (((date.getHours() << 6) | date.getMinutes()) << 5) | (date.getSeconds() / 2), true);
          header.view.setUint16(
            8,
            ((((date.getFullYear() - 1980) << 4) | (date.getMonth() + 1)) << 5) | date.getDate(),
            true,
          );
          header.view.setUint16(22, nameBuf.length, true);
          data.view.setUint32(0, 0x504b0304);
          data.array.set(header.array, 4);
          data.array.set(nameBuf, 30);
          offset += data.array.length;
          ctrl.enqueue(data.array);
        },
        writeFooter() {
          // Fylvo: above 4 GB the sizes after the content have 8 bytes each (Zip64).
          const zip64 = zipObject.uncompressedLength >= MAX32;
          const footer = getDataHelper(zip64 ? 24 : 16);
          footer.view.setUint32(0, 0x504b0708);

          if (zipObject.crc) {
            const size = Math.min(zipObject.uncompressedLength, MAX32);
            zipObject.header.view.setUint32(10, zipObject.crc.get(), true);
            zipObject.header.view.setUint32(14, size, true);
            zipObject.header.view.setUint32(18, size, true);
            footer.view.setUint32(4, zipObject.crc.get(), true);
            if (zip64) {
              footer.view.setBigUint64(8, BigInt(zipObject.uncompressedLength), true);
              footer.view.setBigUint64(16, BigInt(zipObject.uncompressedLength), true);
            } else {
              footer.view.setUint32(8, size, true);
              footer.view.setUint32(12, size, true);
            }
          }

          ctrl.enqueue(footer.array);
          offset += zipObject.compressedLength + footer.array.length;
          next();
        },
        fileLike,
      });

      if (!activeZipObject) {
        activeZipObject = zipObject;
        processNextChunk();
      }
    },
    close() {
      if (closed) throw new TypeError("Cannot close a readable stream that has already been requested to be closed");
      if (!activeZipObject) closeZip();
      closed = true;
    },
  };

  function closeZip() {
    let length = 0;
    let index = 0;
    let indexFilename, file;
    // Fylvo: an entry above 4 GB, or that begins after 4 GB, names its sizes and place in a Zip64 field.
    const needsZip64 = (file) => file.uncompressedLength >= MAX32 || file.offset >= MAX32;
    for (indexFilename = 0; indexFilename < filenames.length; indexFilename++) {
      file = files[filenames[indexFilename]];
      length += 46 + file.nameBuf.length + (needsZip64(file) ? 28 : 0);
    }
    const zip64 = length >= MAX32 || offset >= MAX32 || filenames.length >= MAX16;
    const data = getDataHelper(length + (zip64 ? 76 : 0) + 22);
    for (indexFilename = 0; indexFilename < filenames.length; indexFilename++) {
      file = files[filenames[indexFilename]];
      const extra = needsZip64(file);
      data.view.setUint32(index, 0x504b0102);
      data.view.setUint16(index + 4, extra ? 45 : 20, true);
      data.array.set(file.header.array, index + 6);
      if (file.directory) {
        data.view.setUint8(index + 38, 0x10);
      }
      data.view.setUint32(index + 42, Math.min(file.offset, MAX32), true);
      data.array.set(file.nameBuf, index + 46);
      const entry = index;
      index += 46 + file.nameBuf.length;
      if (extra) {
        data.view.setUint16(entry + 6, 45, true);
        data.view.setUint16(entry + 30, 28, true);
        data.view.setUint32(entry + 20, MAX32, true);
        data.view.setUint32(entry + 24, MAX32, true);
        data.view.setUint32(entry + 42, MAX32, true);
        data.view.setUint16(index, 1, true);
        data.view.setUint16(index + 2, 24, true);
        data.view.setBigUint64(index + 4, BigInt(file.uncompressedLength), true);
        data.view.setBigUint64(index + 12, BigInt(file.compressedLength), true);
        data.view.setBigUint64(index + 20, BigInt(file.offset), true);
        index += 28;
      }
    }
    if (zip64) {
      data.view.setUint32(index, 0x504b0606);
      data.view.setBigUint64(index + 4, 44n, true);
      data.view.setUint16(index + 12, 45, true);
      data.view.setUint16(index + 14, 45, true);
      data.view.setBigUint64(index + 24, BigInt(filenames.length), true);
      data.view.setBigUint64(index + 32, BigInt(filenames.length), true);
      data.view.setBigUint64(index + 40, BigInt(length), true);
      data.view.setBigUint64(index + 48, BigInt(offset), true);
      data.view.setUint32(index + 56, 0x504b0607);
      data.view.setBigUint64(index + 64, BigInt(offset + length), true);
      data.view.setUint32(index + 72, 1, true);
      index += 76;
    }
    data.view.setUint32(index, 0x504b0506);
    data.view.setUint16(index + 8, Math.min(filenames.length, MAX16), true);
    data.view.setUint16(index + 10, Math.min(filenames.length, MAX16), true);
    data.view.setUint32(index + 12, Math.min(length, MAX32), true);
    data.view.setUint32(index + 16, Math.min(offset, MAX32), true);
    ctrl.enqueue(data.array);
    ctrl.close();
  }

  function processNextChunk() {
    if (!activeZipObject) return;
    if (activeZipObject.directory) return activeZipObject.writeFooter(activeZipObject.writeHeader());
    if (activeZipObject.reader) return pump(activeZipObject);
    if (activeZipObject.fileLike.stream) {
      activeZipObject.crc = new Crc32();
      activeZipObject.reader = activeZipObject.fileLike.stream().getReader();
      activeZipObject.writeHeader();
    } else next();
  }
  return new ReadableStream({
    start: (c) => {
      ctrl = c;
      underlyingSource.start && Promise.resolve(underlyingSource.start(zipWriter));
    },
    pull() {
      return processNextChunk() || (underlyingSource.pull && Promise.resolve(underlyingSource.pull(zipWriter)));
    },
  });
}

window.ZIP = createWriter;
