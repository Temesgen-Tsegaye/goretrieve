module goretrieve

go 1.27.1

require (
	github.com/spf13/cobra v1.10.2
	github.com/unitedrhino/docling v1.6.3
	github.com/xuri/excelize/v2 v2.11.0
	golang.org/x/net v0.65.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/JohannesKaufmann/dom v0.2.0 // indirect
	github.com/JohannesKaufmann/html-to-markdown/v2 v2.4.0 // indirect
	github.com/bytexlee/doc v0.0.0-20260702044225-e57d9125d392 // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/dkrisman/gobig2 v0.0.0-20260513123937-51e39052fde6 // indirect
	github.com/hhrutter/tiff v1.0.6 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/ledongthuc/pdf v0.0.0-20261209143936-5d80f2d4399e // indirect
	github.com/mattetti/filebuffer v1.0.1 // indirect
	github.com/mattn/go-runewidth v0.0.27 // indirect
	github.com/mrjoshuak/go-jpeg2000 v1.5.12 // indirect
	github.com/nkiri/xls v0.0.4 // indirect
	github.com/pdfcpu/pdfcpu v0.15.0 // indirect
	github.com/qmuntal/gltf v0.29.0 // indirect
	github.com/raitucarp/epub v0.5.1 // indirect
	github.com/richardlehane/mscfb v1.0.7 // indirect
	github.com/richardlehane/msoleps v1.0.6 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	github.com/tiendc/go-deepcopy v1.7.2 // indirect
	github.com/unitedrhino/go-cad v0.0.0-20261001090957-ddd91eea9618 // indirect
	github.com/xuri/efp v0.0.1 // indirect
	github.com/xuri/nfp v0.0.2-0.20250530014748-2ddeb826f9a9 // indirect
	github.com/yuin/goldmark v1.7.13 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/image v0.44.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

// v1.5.12 of go-jpeg2000 does not match the public checksum database.
// Pin the last verified release instead of disabling module verification.
replace github.com/mrjoshuak/go-jpeg2000 v1.5.12 => github.com/mrjoshuak/go-jpeg2000 v1.5.11
