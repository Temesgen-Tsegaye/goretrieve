package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"github.com/google/uuid"
)



type extracted struct {
	content string
	filePath string
 }



allExtracted:=make(map[string]extracted)



func retrive_contents() {
	file,err:=os.Open(filepath.Join("input_files","company_policy.txt"))
	if err!=nil {
		log.Fatal("Some thing went wrong")
    }
	defer file.Close()
	
	buf:=make([]byte,4096)
	docid:="doc"+uuid.NewString()
	content:=""
	for {

		n,err:=file.Read(buf)

		if(n>0){
			fmt.Print(string(buf[:n]))
			content+string(buf[:n])
		}
		if(err==io.EOF) {

			break
		}
		if(err!=nil) {
			log.Fatal("File reading interupted")

		 }

	}

	

	
	
}


func main () {

	retrive_contents()

  }