package web

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
)

// ExifArtist is the Artist tag of ExifJPEG.
const ExifArtist = "Cnry91c2 Photographer"

// ExifJPEG is an 8×8 JPEG with an APP1 Exif segment whose Artist tag is ExifArtist.
var ExifJPEG = exifJPEG()

func exifJPEG() []byte {
	var img bytes.Buffer
	if err := jpeg.Encode(&img, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		panic(err)
	}
	// TIFF, big-endian: header, one IFD with the Artist tag (0x013B, ASCII), no next IFD, then the string.
	artist := append([]byte(ExifArtist), 0)
	var tiff bytes.Buffer
	tiff.WriteString("MM\x00\x2a")
	_ = binary.Write(&tiff, binary.BigEndian, uint32(8))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(1))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0x013B))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(2))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(len(artist)))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(8+2+12+4))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(0))
	tiff.Write(artist)
	seg := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var out bytes.Buffer
	out.Write(img.Bytes()[:2]) // SOI
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(seg)+2))
	out.Write(seg)
	out.Write(img.Bytes()[2:])
	return out.Bytes()
}
